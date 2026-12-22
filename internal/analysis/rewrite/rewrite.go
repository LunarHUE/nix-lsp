// Package rewrite builds the code actions that write the same program in another
// way: names with or without a `with`, and bindings with or without an inherit or
// a nested set. A rewrite is offered only when every name keeps its meaning. When
// that is not certain, there is none.
package rewrite

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Rewrite is one change to a file.
type Rewrite struct {
	Title string
	Edits []edit.Edit
}

// At returns every rewrite that applies at a position.
func At(tree *syntax.Tree, file *scopes.File, at syntax.Position, names Names) []Rewrite {
	var all []Rewrite
	add := func(r Rewrite, ok bool) {
		if ok {
			all = append(all, r)
		}
	}
	add(ReplaceWith(tree, file, at, names))
	add(UseWith(tree, file, at))
	add(Inherit(tree, at))
	add(Nest(tree, at))
	add(Flatten(tree, at))
	return all
}

// source is a file without syntax errors, and the cursor in it.
type source struct {
	tree   *syntax.Tree
	text   []byte
	tokens func() []syntax.Token // comments included
	at     int
}

func newSource(tree *syntax.Tree, at syntax.Position) (*source, bool) {
	if tree == nil || tree.Root().HasError() {
		return nil, false
	}
	text := tree.Content()
	return &source{tree: tree, text: text, at: tree.OffsetAt(at),
		tokens: sync.OnceValue(func() []syntax.Token { return syntax.Lex(text) })}, true
}

// innermost returns the innermost node at the cursor that match accepts.
func (s *source) innermost(match func(syntax.Node) bool) syntax.Node {
	var found syntax.Node
	s.tree.Walk(func(n syntax.Node) bool {
		if s.at < n.StartByte() || n.EndByte() < s.at {
			return false
		}
		if match(n) {
			found = n
		}
		return true
	})
	return found
}

// tokenAt returns the index of the first token that ends after off.
func (s *source) tokenAt(off int) int {
	return sort.Search(len(s.tokens()), func(i int) bool { return s.tokens()[i].End > off })
}

// next returns the first token from off on that is no comment.
func (s *source) next(off int) syntax.Token {
	for _, t := range s.tokens()[s.tokenAt(off):] {
		if t.Kind != syntax.TokenComment {
			return t
		}
	}
	return syntax.Token{Start: len(s.text), End: len(s.text)}
}

func (s *source) hasComment(start, end int) bool {
	for _, t := range s.tokens()[s.tokenAt(start):] {
		if t.Start >= end {
			break
		}
		if t.Kind == syntax.TokenComment {
			return true
		}
	}
	return false
}

// rewrite returns the finished rewrite if its edits leave a file that parses.
func (s *source) rewrite(title string, edits ...edit.Edit) (Rewrite, bool) {
	slices.SortStableFunc(edits, func(a, b edit.Edit) int { return a.Start - b.Start })
	return Rewrite{title, edits}, edit.Check(context.Background(), s.text, edits)
}

// pathOf returns the names of a variable or of a plain select from one, such as
// `lib.types`.
func pathOf(n syntax.Node) ([]string, bool) {
	switch n.Kind() {
	case "variable_expression":
		return []string{n.Text()}, true
	case "select_expression":
		base := n.ChildByFieldName("expression")
		attrs, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
		if ok && base.Kind() == "variable_expression" && n.ChildByFieldName("default").IsZero() {
			return append([]string{base.Text()}, attrs...), true
		}
	}
	return nil, false
}

// spell writes the path that pathOf read.
func spell(path []string) string {
	var b strings.Builder
	b.WriteString(path[0])
	for _, name := range path[1:] {
		b.WriteString("." + syntax.QuoteAttr(name))
	}
	return b.String()
}

func unparen(n syntax.Node) syntax.Node {
	for n.Kind() == "parenthesized_expression" {
		n = n.ChildByFieldName("expression")
	}
	return n
}
