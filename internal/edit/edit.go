// Package edit builds the text edits the server writes into a user's file. A
// deletion is made from syntax.Targets, so it can only remove nodes the parser
// read without error. When anything is unknown the functions return false and
// the caller offers nothing.
package edit

import (
	"context"
	"sort"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Edit replaces the bytes [Start, End) with Text.
type Edit struct {
	Start, End int
	Text       string
}

// Delete removes every target, last one first. A target alone on its lines
// takes the whole lines with it.
func Delete(src []byte, targets ...syntax.Target) ([]Edit, bool) {
	edits := make([]Edit, 0, len(targets))
	for _, t := range targets {
		if t.Start() >= t.End() || t.End() > len(src) {
			return nil, false
		}
		start, end := wholeLines(src, t.Start(), t.End())
		edits = append(edits, Edit{Start: start, End: end})
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Start > edits[j].Start })
	for i := 1; i < len(edits); i++ {
		if edits[i].End > edits[i-1].Start {
			return nil, false
		}
	}
	return edits, len(edits) > 0
}

// wholeLines widens [start, end) to full lines, including the final line break,
// when only blanks share those lines.
func wholeLines(src []byte, start, end int) (int, int) {
	s, e := start, end
	for s > 0 && (src[s-1] == ' ' || src[s-1] == '\t') {
		s--
	}
	for e < len(src) && (src[e] == ' ' || src[e] == '\t') {
		e++
	}
	if s > 0 && src[s-1] != '\n' && src[s-1] != '\r' {
		return start, end
	}
	if e == len(src) {
		return s, e
	}
	switch {
	case src[e] == '\n':
		return s, e + 1
	case src[e] == '\r' && e+1 < len(src) && src[e+1] == '\n':
		return s, e + 2
	case src[e] == '\r':
		return s, e + 1
	}
	return start, end
}

// InsertFormal adds name after the last formal. A formal cannot be quoted, so a
// name that is not a plain identifier is refused.
func InsertFormal(slot syntax.FormalSlot, name string) ([]Edit, bool) {
	if !slot.Accepts(name) {
		return nil, false
	}
	return []Edit{{Start: slot.Offset(), End: slot.Offset(), Text: ", " + name}}, true
}

// Apply returns src with edits applied. It reports false when an edit is out of
// range or two overlap.
func Apply(src []byte, edits []Edit) ([]byte, bool) {
	sorted := append([]Edit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })
	var out []byte
	at := 0
	for _, e := range sorted {
		if e.Start < at || e.End < e.Start || e.End > len(src) {
			return nil, false
		}
		out = append(append(out, src[at:e.Start]...), e.Text...)
		at = e.End
	}
	return append(out, src[at:]...), true
}

// Check reports whether edits can be applied to src without cutting a token in
// two or adding a syntax error. After an unclosed quote the parser may read as
// code what is still string text, so the tokens are checked too.
func Check(ctx context.Context, src []byte, edits []Edit) bool {
	edited, ok := Apply(src, edits)
	if !ok || len(edits) == 0 {
		return false
	}
	tokens := syntax.Lex(src)
	insideToken := func(off int) bool {
		i := sort.Search(len(tokens), func(i int) bool { return tokens[i].End > off })
		return i < len(tokens) && tokens[i].Start < off
	}
	for _, e := range edits {
		if insideToken(e.Start) || insideToken(e.End) {
			return false
		}
	}
	before, err := syntax.ParseCtx(ctx, src)
	if err != nil {
		return false
	}
	after, err := syntax.ParseCtx(ctx, edited)
	if err != nil {
		return false
	}
	return after.ErrorCount() <= before.ErrorCount()
}
