package scopes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// optionread.go finds the reads of options that have a fallback, and the places that
// say that a name is real.

// OptionRead is a read such as `config.a.b or 1`.
type OptionRead struct {
	// Path has the names up to the first one that only evaluation can tell.
	Path []string
	// Names has the ranges of the last names of Path, those written in the read. The
	// others are in the value of a local name such as cfg.
	Names []syntax.Range
	// Fallback is the expression after `or`.
	Fallback syntax.Node
}

// OptionReads returns the reads of config in tree that have a fallback.
func (f *File) OptionReads(tree *syntax.Tree) []OptionRead {
	var reads []OptionRead
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "select_expression" {
			return true
		}
		fallback := n.ChildByFieldName("default")
		if fallback.IsZero() {
			return true
		}
		base := f.Origin(n.ChildByFieldName("expression"))
		if base.Kind != OriginConfig {
			return true
		}
		read := OptionRead{Path: slices.Clone(base.Rest), Fallback: fallback}
		for _, segment := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
			name, ok := segment.Static()
			if !ok {
				break
			}
			read.Path, read.Names = append(read.Path, name), append(read.Names, segment.Range())
		}
		reads = append(reads, read)
		return true
	})
	return reads
}

// NamesInUse returns those of names that tree uses in a way that would fail or make no
// sense if no such attribute existed: to set it, to read it without a fallback, to
// test for it, or as a string that names an attribute. A name in a comment, a name
// that a let gives, and a read with a fallback say nothing.
func NamesInUse(tree *syntax.Tree, names map[string]bool) map[string]bool {
	found := map[string]bool{}
	add := func(n syntax.Node) {
		if name, ok := syntax.StaticName(n); ok && names[name] {
			found[name] = true
		}
	}
	addAll := func(nodes []syntax.Node) {
		for _, n := range nodes {
			add(n)
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "binding":
			path := n.ChildByFieldName("attrpath").NamedChildren()
			if n.Parent().Parent().Kind() == "let_expression" {
				path = path[min(1, len(path)):]
			}
			addAll(path)
		case "inherit", "inherit_from":
			addAll(n.ChildByFieldName("attrs").NamedChildren())
		case "select_expression":
			if n.ChildByFieldName("default").IsZero() {
				addAll(n.ChildByFieldName("attrpath").NamedChildren())
			}
		case "has_attr_expression":
			addAll(n.ChildByFieldName("attrpath").NamedChildren())
		case "string_fragment":
			// A string with spaces is text for people or a script. One in an attribute
			// path is a case above.
			text := n.Text()
			if strings.ContainsAny(text, " \t\n") || n.Parent().Parent().Kind() == "attrpath" {
				break
			}
			for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !nameRune(r) }) {
				if names[word] {
					found[word] = true
				}
			}
		}
		return true
	})
	return found
}

func nameRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '_' || r == '-' || r == '\''
}
