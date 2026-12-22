// Package fixes builds quick fixes from a parsed file and its scopes. A fix is
// offered only when it leaves the rest of the file meaning the same, adds no
// syntax error and leaves no new unused binding behind. When that is not
// certain, there is no fix.
package fixes

import (
	"bytes"
	"slices"
	"sort"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxFixes bounds the fixes of one request. Each is checked against the whole
// file, so a selection must not ask for one per binding.
const maxFixes = 10

// Fix is one change to a file.
type Fix struct {
	Title string
	// Code and Range name the diagnostic the fix solves. Code is empty when the
	// problem has none, and Range is then the text the fix belongs to.
	Code  string
	Range syntax.Range
	Edits []edit.Edit
}

// Names answers questions about the packages of nixpkgs.
type Names interface {
	// Known reports whether pkgs.name exists.
	Known(name string) bool
	// Commands returns the packages whose main program is name, best first.
	Commands(name string) []string
}

// source is a file with its tokens, and the bytes the request is about.
type source struct {
	file   *scopes.File
	tree   *syntax.Tree
	text   []byte
	tokens func() []syntax.Token // most requests need none
	lo, hi int

	// bindings and calls are built when first asked for.
	bindings map[int]*scopes.Binding
	calls    map[int]syntax.Node
}

func newSource(file *scopes.File, tree *syntax.Tree, at syntax.Range) *source {
	text := tree.Content()
	return &source{file: file, tree: tree, text: text, tokens: sync.OnceValue(func() []syntax.Token { return syntax.Lex(text) }),
		lo: tree.OffsetAt(at.Start), hi: tree.OffsetAt(at.End)}
}

// touches reports whether the request is about r.
func (s *source) touches(r syntax.Range) bool {
	return s.tree.OffsetAt(r.Start) <= s.hi && s.lo <= s.tree.OffsetAt(r.End)
}

// bindingAt returns the binding whose name starts at off, or nil.
func (s *source) bindingAt(off int) *scopes.Binding {
	if s.bindings == nil {
		s.bindings = make(map[int]*scopes.Binding, len(s.file.Bindings))
		for _, b := range s.file.Bindings {
			s.bindings[s.tree.OffsetAt(b.NameRange.Start)] = b
		}
	}
	return s.bindings[off]
}

// callAt returns the application of the name that starts at off, or zero when
// the name there is not applied.
func (s *source) callAt(off int) syntax.Node {
	if s.calls == nil {
		s.calls = make(map[int]syntax.Node)
		s.tree.Walk(func(n syntax.Node) bool {
			if f, _, ok := syntax.Application(n); ok && f.Kind() == "variable_expression" {
				s.calls[f.StartByte()] = n
			}
			return true
		})
	}
	return s.calls[off]
}

// tokenAt returns the index of the first token that ends after off.
func (s *source) tokenAt(off int) int {
	return sort.Search(len(s.tokens()), func(i int) bool { return s.tokens()[i].End > off })
}

func (s *source) isComment(i int) bool {
	return i >= 0 && i < len(s.tokens()) && s.tokens()[i].Kind == syntax.TokenComment
}

func (s *source) isPunct(i int, text string) bool {
	return i >= 0 && i < len(s.tokens()) && s.tokens()[i].Kind == syntax.TokenPunct &&
		string(s.text[s.tokens()[i].Start:s.tokens()[i].End]) == text
}

// nextCode returns the index of the first token from i on that is no comment,
// going by step.
func (s *source) nextCode(i, step int) int {
	for s.isComment(i) {
		i += step
	}
	return i
}

// lineBreaks counts the line breaks between two offsets.
func (s *source) lineBreaks(from, to int) int {
	return bytes.Count(s.text[from:to], []byte("\n"))
}

// startsLine reports whether only blanks stand before off on its line.
func (s *source) startsLine(off int) bool {
	before := bytes.TrimRight(s.text[:off], " \t")
	return len(before) == 0 || before[len(before)-1] == '\n'
}

// endsLine reports whether only blanks stand after off on its line.
func (s *source) endsLine(off int) bool {
	after := bytes.TrimLeft(s.text[off:], " \t\r")
	return len(after) == 0 || after[0] == '\n'
}

// span is the text [start, end).
type span struct{ start, end int }

// withComments widens sp by the comments that belong to it: those on the lines
// right above, and the one behind it when sp has the line to itself.
func (s *source) withComments(sp span) span {
	return s.withCommentBehind(s.withCommentsAbove(sp))
}

func (s *source) withCommentsAbove(sp span) span {
	for i := s.tokenAt(sp.start) - 1; s.isComment(i); i-- {
		c := s.tokens()[i]
		if s.lineBreaks(c.End, sp.start) > 1 || !s.startsLine(c.Start) {
			break
		}
		sp.start = c.Start
	}
	return sp
}

func (s *source) withCommentBehind(sp span) span {
	i := s.tokenAt(sp.end)
	if s.startsLine(sp.start) && s.isComment(i) && s.lineBreaks(sp.end, s.tokens()[i].Start) == 0 && s.endsLine(s.tokens()[i].End) {
		sp.end = s.tokens()[i].End
	}
	return sp
}

// withBlanks widens sp by the blanks that would be left over. first and last
// report whether sp is at that end of its list.
func (s *source) withBlanks(sp span, first, last bool) span {
	if s.startsLine(sp.start) && s.endsLine(sp.end) {
		start := len(bytes.TrimRight(s.text[:sp.start], " \t"))
		end := len(s.text)
		if i := bytes.IndexByte(s.text[sp.end:], '\n'); i >= 0 {
			end = sp.end + i + 1
		}
		above := s.blankLineAbove(start)
		below := s.blankLineBelow(end)
		if below > end && (first || above < start) {
			end = below
		} else if last && above < start {
			start = above
		}
		return span{start, end}
	}
	blanksBefore := len(bytes.TrimRight(s.text[:sp.start], " \t"))
	if sp.end < len(s.text) && s.text[sp.end] == ';' {
		// The ';' of an inherit moves up to the last name that is left.
		if i := s.tokenAt(sp.start) - 1; !s.isComment(i) {
			blanksBefore = len(bytes.TrimRight(s.text[:sp.start], " \t\r\n"))
		}
		return span{blanksBefore, sp.end}
	}
	if s.endsLine(sp.end) {
		return span{blanksBefore, sp.end}
	}
	if blanksBefore < sp.start || s.startsLine(sp.start) {
		for sp.end < len(s.text) && (s.text[sp.end] == ' ' || s.text[sp.end] == '\t') {
			sp.end++
		}
	}
	return sp
}

// blankLineAbove returns the start of the blank line that ends at off, or off.
func (s *source) blankLineAbove(off int) int {
	if off == 0 {
		return off
	}
	start := bytes.LastIndexByte(s.text[:off-1], '\n') + 1
	if len(bytes.TrimSpace(s.text[start:off])) > 0 {
		return off
	}
	return start
}

// blankLineBelow returns the end of the blank line that starts at off, or off.
func (s *source) blankLineBelow(off int) int {
	i := bytes.IndexByte(s.text[off:], '\n')
	if i < 0 || len(bytes.TrimSpace(s.text[off:off+i])) > 0 {
		return off
	}
	return off + i + 1
}

// safe reports whether edits change exactly the tokens they cover. It catches a
// change that joins its neighbours into another token, or into a comment.
func (s *source) safe(edits []edit.Edit) bool {
	if len(edits) == 0 {
		return false
	}
	out, ok := edit.Apply(s.text, edits)
	if !ok {
		return false
	}
	var want [][]byte
	at := 0
	for _, e := range edits {
		for ; at < len(s.tokens()) && s.tokens()[at].Start < e.Start; at++ {
			if s.tokens()[at].End > e.Start {
				return false
			}
			want = append(want, s.text[s.tokens()[at].Start:s.tokens()[at].End])
		}
		for _, t := range syntax.Lex([]byte(e.Text)) {
			want = append(want, []byte(e.Text[t.Start:t.End]))
		}
		for ; at < len(s.tokens()) && s.tokens()[at].Start < e.End; at++ {
			if s.tokens()[at].End > e.End {
				return false
			}
		}
	}
	for _, t := range s.tokens()[at:] {
		want = append(want, s.text[t.Start:t.End])
	}
	got := syntax.Lex(out)
	return slices.EqualFunc(got, want, func(t syntax.Token, text []byte) bool {
		return bytes.Equal(out[t.Start:t.End], text)
	})
}

// sorted orders edits by position and drops those inside another one.
func sorted(edits []edit.Edit) []edit.Edit {
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].Start != edits[j].Start {
			return edits[i].Start < edits[j].Start
		}
		return edits[i].End > edits[j].End
	})
	var out []edit.Edit
	for _, e := range edits {
		if n := len(out); n > 0 && e.End <= out[n-1].End && e.Start < out[n-1].End {
			continue
		}
		out = append(out, e)
	}
	return out
}
