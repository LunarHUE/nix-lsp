// Package ignore reads the comments that silence diagnostics.
//
//	# nixls: ignore                       every diagnostic
//	# nixls: ignore unused-binding, ...   only these codes
//	# nixls: ignore-file [codes]          the same for the whole file
//	# nixls: ignore unused-binding -- why  text after -- is a reason
//	# deadnix: skip                       unused-binding on the next line
//
// A comment that shares its line with code covers the diagnostics that start on
// that line. A comment on its own line covers the next line of code. ignore-file
// counts only above the first line of code. A `/* */` comment works the same if
// it fits on one line.
package ignore

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	// CodeUnknownIgnore marks a code in an ignore comment that does not exist.
	CodeUnknownIgnore = "unknown-ignore-code"

	// CodeSyntaxError and CodeMissingSyntax are the codes of syntax.Diagnostics.
	// No comment silences them.
	CodeSyntaxError   = "syntax-error"
	CodeMissingSyntax = "missing-syntax"
)

const (
	nixlsMarker   = "nixls:"
	deadnixMarker = "deadnix:"
	deadnixSkip   = "deadnix: skip"

	// maxDistance is the largest edit distance a did-you-mean suggestion bridges.
	maxDistance = 3
)

// Rules are the ignore comments of one file. The zero value silences nothing.
type Rules struct {
	file  codeSet
	lines map[int]codeSet
	named []namedCode
}

// codeSet holds the silenced codes. The key "" stands for every code.
type codeSet map[string]bool

func (s codeSet) has(code string) bool { return s[""] || s[code] }

// add returns s with codes added, or with every code when there are none.
func (s codeSet) add(codes []namedCode) codeSet {
	if s == nil {
		s = codeSet{}
	}
	if len(codes) == 0 {
		s[""] = true
	}
	for _, c := range codes {
		s[c.name] = true
	}
	return s
}

type namedCode struct {
	name string
	at   syntax.Range
}

// Parse reads the ignore comments of tree.
func Parse(tree *syntax.Tree) Rules {
	src := tree.Content()
	if !bytes.Contains(src, []byte(nixlsMarker)) && !bytes.Contains(src, []byte(deadnixMarker)) {
		return Rules{}
	}
	var r Rules
	for _, d := range directives(tree, src, syntax.Lex(src)) {
		r.named = append(r.named, d.codes...)
		if d.file {
			r.file = r.file.add(d.codes)
			continue
		}
		codes := d.codes
		if d.deadnix {
			codes = []namedCode{{name: static.CodeUnusedBinding}}
		}
		for _, line := range d.lines {
			if r.lines == nil {
				r.lines = map[int]codeSet{}
			}
			r.lines[line] = r.lines[line].add(codes)
		}
	}
	return r
}

// Silences reports whether a comment covers d.
func (r Rules) Silences(d syntax.Diagnostic) bool {
	return canSilence(d.Code) && (r.file.has(d.Code) || r.lines[d.Range.Start.Line].has(d.Code))
}

func canSilence(code string) bool {
	return code != "" && code != CodeSyntaxError && code != CodeMissingSyntax
}

// Filter returns the diagnostics that no comment silences. It does not change
// the given slice, and returns it as it is when nothing is silenced.
func (r Rules) Filter(diagnostics []syntax.Diagnostic) []syntax.Diagnostic {
	if !slices.ContainsFunc(diagnostics, r.Silences) {
		return slices.Clip(diagnostics)
	}
	kept := make([]syntax.Diagnostic, 0, len(diagnostics))
	for _, d := range diagnostics {
		if !r.Silences(d) {
			kept = append(kept, d)
		}
	}
	return kept
}

// Unknown returns a warning for each code in a comment that is not in known,
// the list of every code of this server. ShellCheck has its own, which nobody lists here.
func (r Rules) Unknown(known []string) []syntax.Diagnostic {
	var diagnostics []syntax.Diagnostic
	for _, c := range r.named {
		if slices.Contains(known, c.name) || shellcode.IsCode(c.name) {
			continue
		}
		message := fmt.Sprintf("unknown diagnostic code %q", c.name)
		if near := nearest(c.name, known); near != "" {
			message += fmt.Sprintf("; did you mean %q?", near)
		}
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message: message, Range: c.at, Code: CodeUnknownIgnore, Severity: syntax.SeverityWarning,
		})
	}
	return diagnostics
}

func nearest(name string, known []string) string {
	best, distance := "", maxDistance+1
	for _, k := range known {
		// The length difference is a lower bound, so a long name costs nothing.
		if len(name) > len(k)+maxDistance {
			continue
		}
		if d := editdist.Levenshtein(name, k); d < distance {
			best, distance = k, d
		}
	}
	return best
}

// directive is one comment that silences something.
type directive struct {
	file, deadnix bool
	// codes are the codes it names. None means every code.
	codes []namedCode
	// end is the offset where another code can be added.
	end int
	// lines are the lines whose diagnostics it covers.
	lines []int
}

// directives returns the ignore comments among tokens in source order.
func directives(tree *syntax.Tree, src []byte, tokens []syntax.Token) []directive {
	var found []directive
	// The comments in found[pending:] wait for the next token of code.
	pending := 0
	codeEnd := -1 // where the last token of code ends
	settle := func(next int) {
		for i := pending; i < len(found); i++ {
			d := &found[i]
			line := tree.PositionAt(d.end).Line
			switch {
			case d.deadnix:
				// deadnix looks back from a binding over at most one line break.
				if line == next {
					d.lines = append(d.lines, line)
				}
				d.lines = append(d.lines, line+1)
			case d.file || len(d.lines) > 0:
			case next >= 0:
				d.lines = []int{next}
			}
		}
		pending = len(found)
	}
	for _, token := range tokens {
		if token.Kind != syntax.TokenComment {
			if pending < len(found) {
				next := tree.PositionAt(token.Start).Line
				if codeEnd < 0 {
					// ignore-file must be above the first line of code.
					found = slices.DeleteFunc(found, func(d directive) bool {
						return d.file && tree.PositionAt(d.end).Line == next
					})
				}
				settle(next)
			}
			codeEnd = token.End
			continue
		}
		d, ok := parseComment(tree, src, token)
		if !ok || d.file && codeEnd >= 0 {
			continue
		}
		if line := tree.PositionAt(token.Start).Line; !d.deadnix && codeEnd > 0 && tree.PositionAt(codeEnd).Line == line {
			d.lines = []int{line}
		}
		found = append(found, d)
	}
	settle(-1)
	return found
}

// parseComment reads the directive in a comment that fits on one line.
func parseComment(tree *syntax.Tree, src []byte, token syntax.Token) (directive, bool) {
	text := string(src[token.Start:token.End])
	if strings.ContainsAny(text, "\r\n") {
		return directive{}, false
	}
	// deadnix accepts its marker anywhere in a comment.
	if strings.Contains(text, deadnixSkip) {
		return directive{deadnix: true, end: token.End}, true
	}
	if strings.HasPrefix(text, "/*") {
		text = strings.TrimSuffix(text, "*/")
	}
	at := len(text) - len(strings.TrimLeft(text, "#/* \t"))
	rest, ok := strings.CutPrefix(text[at:], nixlsMarker)
	if !ok {
		return directive{}, false
	}
	at = len(text) - len(rest)

	var words []namedCode
	end := 0
	for at < len(text) {
		if strings.IndexByte(", \t", text[at]) >= 0 {
			at++
			continue
		}
		length := strings.IndexAny(text[at:], ", \t")
		if length < 0 {
			length = len(text) - at
		}
		if text[at:at+length] == "--" {
			break
		}
		start := token.Start + at
		at += length
		end = token.Start + at
		words = append(words, namedCode{
			name: string(src[start:end]),
			at:   syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)},
		})
	}
	if len(words) == 0 || words[0].name != "ignore" && words[0].name != "ignore-file" {
		return directive{}, false
	}
	return directive{file: words[0].name == "ignore-file", codes: words[1:], end: end}, true
}
