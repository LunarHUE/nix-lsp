package ignore

import (
	"bytes"
	"slices"
	"sort"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Insert returns the edit that silences d with a comment. It adds the code to an
// ignore comment that already covers the line, and otherwise puts a new comment
// above it. It reports false when d cannot be silenced, when a comment silences
// it already, and when the line starts inside a string or a block comment.
func Insert(tree *syntax.Tree, d syntax.Diagnostic) ([]edit.Edit, bool) {
	if !canSilence(d.Code) || Parse(tree).Silences(d) {
		return nil, false
	}
	src := tree.Content()
	tokens := syntax.Lex(src)
	line := d.Range.Start.Line
	for _, dir := range slices.Backward(directives(tree, src, tokens)) {
		if !dir.file && !dir.deadnix && slices.Contains(dir.lines, line) {
			return []edit.Edit{{Start: dir.end, End: dir.end, Text: ", " + d.Code}}, true
		}
	}

	start := tree.OffsetAt(syntax.Position{Line: line})
	// next is the first token that ends after the line starts.
	next := sort.Search(len(tokens), func(i int) bool { return tokens[i].End > start })
	if next == len(tokens) || tokens[next].Start < start {
		return nil, false
	}
	// A string can end its text with the line break, right before `${` or the closing quotes.
	if next > 0 && tokens[next-1].Kind == syntax.TokenStringText && tokens[next-1].End == start {
		return nil, false
	}
	// The new comment covers the next token of code, which must be on d's line.
	code := slices.IndexFunc(tokens[next:], func(t syntax.Token) bool { return t.Kind != syntax.TokenComment })
	if code < 0 || tree.PositionAt(tokens[next+code].Start).Line != line {
		return nil, false
	}
	// Go above a comment that must stay right before the code.
	for ; next > 0 && bindsToNext(src, tokens[next-1]); next-- {
		comment := tokens[next-1]
		at := tree.PositionAt(comment.Start).Line
		if tree.PositionAt(comment.End).Line+1 != tree.PositionAt(start).Line {
			break
		}
		start = tree.OffsetAt(syntax.Position{Line: at})
		if next > 1 && tokens[next-2].End > start {
			return nil, false
		}
	}

	rest := src[start:]
	indent := rest[:len(rest)-len(bytes.TrimLeft(rest, " \t"))]
	return []edit.Edit{{Start: start, End: start, Text: string(indent) + "# " + nixlsMarker + " ignore " + d.Code + newline(src, start)}}, true
}

// bindsToNext reports whether a comment is about the code right after it: a doc
// comment, or a deadnix marker.
func bindsToNext(src []byte, token syntax.Token) bool {
	text := src[token.Start:token.End]
	return token.Kind == syntax.TokenComment &&
		(bytes.HasPrefix(text, []byte("/**")) || bytes.Contains(text, []byte(deadnixSkip)))
}

// newline returns the line break before start, or on the first line the one that
// ends it.
func newline(src []byte, start int) string {
	if start == 0 {
		start = bytes.IndexByte(src, '\n') + 1
	}
	if bytes.HasSuffix(src[:start], []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}
