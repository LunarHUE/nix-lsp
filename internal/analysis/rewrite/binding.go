package rewrite

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// entry returns the innermost binding or inherit at the cursor.
func (s *source) entry() syntax.Node {
	return s.innermost(func(n syntax.Node) bool {
		return n.Kind() == "binding" || n.Kind() == "inherit" || n.Kind() == "inherit_from"
	})
}

// Inherit turns `x = a.x;` into `inherit (a) x;` and back. Both look a up in the
// same scope, also in a rec set or a let.
func Inherit(tree *syntax.Tree, at syntax.Position) (Rewrite, bool) {
	s, ok := newSource(tree, at)
	if !ok {
		return Rewrite{}, false
	}
	entry := s.entry()
	path, ok := pathOf(entry.ChildByFieldName("expression"))
	if !ok || s.hasComment(entry.StartByte(), entry.EndByte()) {
		return Rewrite{}, false
	}
	var text string
	switch entry.Kind() {
	case "binding":
		names, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
		last := len(path) - 1
		if !ok || len(names) != 1 || last == 0 || path[last] != names[0] {
			return Rewrite{}, false
		}
		text = "inherit (" + spell(path[:last]) + ") " + syntax.QuoteAttr(names[0]) + ";"
	case "inherit_from":
		names, ok := syntax.StaticPath(entry.ChildByFieldName("attrs"))
		if !ok || len(names) != 1 {
			return Rewrite{}, false
		}
		text = syntax.QuoteAttr(names[0]) + " = " + spell(append(path, names[0])) + ";"
	}
	return s.rewrite("Write as '"+text+"'", edit.Edit{Start: entry.StartByte(), End: entry.EndByte(), Text: text})
}

// Nest turns `a.b = 1;` into `a = { b = 1; };`.
func Nest(tree *syntax.Tree, at syntax.Position) (Rewrite, bool) {
	s, entry, ok := bindingAt(tree, at)
	if !ok {
		return Rewrite{}, false
	}
	attrs := entry.ChildByFieldName("attrpath").NamedChildren()
	if len(attrs) < 2 || !merges(entry, attrs[:1]) {
		return Rewrite{}, false
	}
	from, to := attrs[0].EndByte(), attrs[1].StartByte()
	if s.hasComment(from, to) {
		return Rewrite{}, false
	}
	inner := s.text[to:attrs[len(attrs)-1].EndByte()]
	return s.rewrite("Write as '"+attrs[0].Text()+" = { "+string(inner)+" = ...; };'",
		edit.Edit{Start: from, End: to, Text: " = { "},
		edit.Edit{Start: entry.EndByte(), End: entry.EndByte(), Text: " };"})
}

// Flatten turns `a = { b = 1; };` into `a.b = 1;`. A rec set stays, because its
// names are visible inside it.
func Flatten(tree *syntax.Tree, at syntax.Position) (Rewrite, bool) {
	s, entry, ok := bindingAt(tree, at)
	if !ok {
		return Rewrite{}, false
	}
	value := entry.ChildByFieldName("expression")
	inner := value.Entries()
	attrpath := entry.ChildByFieldName("attrpath")
	if value.Kind() != "attrset_expression" || len(inner) != 1 || inner[0].Kind() != "binding" ||
		!merges(entry, attrpath.NamedChildren()) ||
		s.hasComment(attrpath.EndByte(), inner[0].StartByte()) || s.hasComment(inner[0].EndByte(), entry.EndByte()) {
		return Rewrite{}, false
	}
	return s.rewrite("Write as '"+attrpath.Text()+"."+inner[0].ChildByFieldName("attrpath").Text()+" = ...;'",
		edit.Edit{Start: attrpath.EndByte(), End: inner[0].StartByte(), Text: "."},
		edit.Edit{Start: inner[0].EndByte(), End: entry.EndByte()})
}

// bindingAt returns the binding whose name is at a position.
func bindingAt(tree *syntax.Tree, at syntax.Position) (*source, syntax.Node, bool) {
	s, ok := newSource(tree, at)
	if !ok {
		return nil, syntax.Node{}, false
	}
	entry := s.entry()
	return s, entry, entry.Kind() == "binding" && s.at <= entry.ChildByFieldName("attrpath").EndByte()
}

// merges reports whether every other definition of the attribute that names leads
// to in entry is a path or a plain set. Nix merges those with either form of entry.
// A rec set is refused, because it would take in the names of entry.
func merges(entry syntax.Node, names []syntax.Node) bool {
	var path []string
	for _, name := range names {
		static, ok := syntax.StaticName(name)
		if !ok {
			return false
		}
		path = append(path, static)
	}
	// The set around entry may be one of several definitions too, so look the
	// attribute up from the outermost literal set.
	set := setAround(entry)
	for !set.IsZero() {
		outer := set.Parent()
		for outer.Kind() == "parenthesized_expression" {
			outer = outer.Parent()
		}
		before, ok := syntax.StaticPath(outer.ChildByFieldName("attrpath"))
		if set.Kind() == "let_expression" || set.Kind() == "let_attrset_expression" || outer.Kind() != "binding" || !ok {
			break
		}
		path = append(before, path...)
		set = setAround(outer)
	}
	all := attrset.Of(set)
	if all == nil {
		all = attrset.OfLet(set)
	}
	attr, rest := all.Lookup(path)
	if attr == nil || len(rest) > 0 {
		return false
	}
	return !slices.ContainsFunc(attr.Defs, func(def attrset.Def) bool {
		return def.Entry != entry && (def.Entry.Kind() != "binding" ||
			!def.Value.IsZero() && unparen(def.Value).Kind() != "attrset_expression")
	})
}

// setAround returns the attribute set or let that holds a binding.
func setAround(entry syntax.Node) syntax.Node {
	set := entry.Parent()
	if set.Kind() == "binding_set" {
		set = set.Parent()
	}
	return set
}
