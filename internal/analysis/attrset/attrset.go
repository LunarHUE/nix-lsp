// Package attrset models a Nix attribute set as the names it defines rather
// than the bindings it is written with. `a.b = 1; a.c = 2;`, `a = { b = 1; };
// a = { c = 2; };` and quoted spellings of either give the same Set, following
// the merge rules of the Nix parser.
//
// Everything here holds syntax nodes. Copy ranges and strings out before
// storing anything in a memoized fact.
package attrset

import (
	"math"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Set is the merged content of an attribute set or a let. A nil *Set stands for
// "not a literal set" and is safe to use.
type Set struct {
	Attrs []*Attr // in order of first definition
	// Incomplete reports that the set may hold names missing from Attrs,
	// because of a dynamic name or a syntax error. A failed Lookup then proves
	// nothing.
	Incomplete bool

	index  map[string]*Attr
	broken bool // has a syntax error, so a repeated name may be misread
}

// Broken reports that the set has a syntax error, so that its names are not certain.
func (s *Set) Broken() bool { return s.broken }

// Attr is one attribute with every place that defines it.
type Attr struct {
	Name string
	Defs []Def // in source order, never empty
	// Set is the attribute's merged content, or nil when its value is anything
	// but a literal set and has to be evaluated or followed.
	Set *Set
}

// Def is one place that defines an attribute.
type Def struct {
	Name  syntax.AttrName
	Entry syntax.Node // the binding, inherit or inherit_from
	// Value is zero for an inherited name and for a prefix, like a in `a.b = 1`.
	Value syntax.Node
}

// Duplicate is a definition Nix rejects because the attribute already exists.
type Duplicate struct {
	Path  []string // from the outermost literal set
	First Def
	Def
}

// Of returns the merged content of a literal attribute set, looking through
// parentheses, or nil for any other expression.
func Of(expr syntax.Node) *Set {
	return new(merger).literal(expr)
}

// OfLet returns the merged bindings of a let expression, or nil for any other
// node.
func OfLet(node syntax.Node) *Set {
	switch node.Kind() {
	case "let_expression", "let_attrset_expression":
		return new(merger).set(node)
	}
	return nil
}

// Lookup follows path as far as literal sets go. It returns the last attribute
// found, nil if there is none, and the names left over. With names left over, an
// attr.Set of nil means they are inside a value this package cannot see into;
// otherwise the literal set has no such name, unless it is Incomplete.
func (s *Set) Lookup(path []string) (attr *Attr, rest []string) {
	for i, name := range path {
		if s == nil || s.index[name] == nil {
			return attr, path[i:]
		}
		attr = s.index[name]
		s = attr.Set
	}
	return attr, nil
}

// Duplicates returns every duplicate definition in the file, in source order.
// Sets with a syntax error are left out.
func Duplicates(tree *syntax.Tree) []Duplicate {
	return DuplicatesNear(tree, 0, math.MaxInt)
}

// DuplicatesNear is Duplicates without the sets that do not touch the bytes from lo
// to hi. It returns every duplicate in that range, and may return others.
func DuplicatesNear(tree *syntax.Tree, lo, hi int) []Duplicate {
	m := &merger{merged: make(map[int]bool)}
	tree.WalkNear(lo, hi, func(n syntax.Node) bool {
		switch n.Kind() {
		case "attrset_expression", "rec_attrset_expression", "let_expression", "let_attrset_expression":
			if !m.merged[n.StartByte()] {
				m.set(n)
			}
		}
		return true
	})
	slices.SortStableFunc(m.duplicates, func(a, b Duplicate) int {
		return a.Entry.StartByte() - b.Entry.StartByte()
	})
	return m.duplicates
}

// At returns the definition whose name is at pos, in an attribute set or a let.
func At(tree *syntax.Tree, pos syntax.Position) (Def, bool) {
	offset := tree.OffsetAt(pos)
	for n := tree.Root(); !n.IsZero(); n = childAt(n, offset) {
		names, ok := entryNames(n)
		i := names.IndexAt(pos)
		if i < 0 {
			continue
		}
		if _, static := names[i].Static(); static {
			return defAt(n, names, i), ok
		}
	}
	return Def{}, false
}

// childAt returns the child containing offset, or else one that ends there.
func childAt(n syntax.Node, offset int) syntax.Node {
	var touching syntax.Node
	for _, child := range n.NamedChildren() {
		if child.StartByte() <= offset && offset < child.EndByte() {
			return child
		}
		if child.EndByte() == offset {
			touching = child
		}
	}
	return touching
}

// merger builds sets. Its fields collect what Duplicates needs.
type merger struct {
	duplicates []Duplicate
	merged     map[int]bool // start bytes of sets already seen, if wanted
}

// literal is Of. Only parentheses are transparent to Nix's merging.
func (m *merger) literal(expr syntax.Node) *Set {
	if expr = literalSet(expr); expr.IsZero() {
		return nil
	}
	return m.set(expr)
}

// literalSet strips parentheses and returns the attribute set inside, or zero.
func literalSet(expr syntax.Node) syntax.Node {
	for expr.Kind() == "parenthesized_expression" {
		expr = expr.ChildByFieldName("expression")
	}
	switch expr.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		return expr
	}
	return syntax.Node{}
}

func (m *merger) set(node syntax.Node) *Set {
	s := newSet(node.HasError())
	m.add(s, node, nil)
	return s
}

func newSet(broken bool) *Set {
	return &Set{Incomplete: broken, broken: broken, index: make(map[string]*Attr)}
}

// add merges the entries of a set or let node, found at path, into s.
func (m *merger) add(s *Set, node syntax.Node, path []string) {
	if m.merged != nil {
		m.merged[node.StartByte()] = true
	}
	for _, entry := range node.Entries() {
		names, ok := entryNames(entry)
		if !ok {
			s.Incomplete = true
			continue
		}
		if entry.Kind() == "binding" {
			m.bind(s, entry, names, path)
			continue
		}
		for i, name := range names {
			if static, ok := name.Static(); ok {
				m.define(s, static, defAt(entry, names, i), false, path)
			} else {
				s.Incomplete = true
			}
		}
	}
}

// bind merges one binding, walking its attribute path down from s.
func (m *merger) bind(s *Set, entry syntax.Node, names syntax.AttrPath, path []string) {
	for i, name := range names {
		static, ok := name.Static()
		if !ok {
			s.Incomplete = true
			return
		}
		def := defAt(entry, names, i)
		value := literalSet(def.Value)
		attr := m.define(s, static, def, i < len(names)-1 || !value.IsZero(), path)
		if attr == nil {
			return
		}
		path = append(path[:len(path):len(path)], static)
		if !value.IsZero() {
			// Entries from two literals are only comparable if both are sound.
			attr.Set.broken = attr.Set.broken || value.HasError() || len(attr.Defs) > 1 && s.broken
			attr.Set.Incomplete = attr.Set.Incomplete || value.HasError()
			m.add(attr.Set, value, path)
		}
		s = attr.Set
	}
}

// define records def in s. The attribute may already exist only if both the old
// and the new definition are literal sets, which nested says of the new one;
// otherwise define records a duplicate and returns nil.
func (m *merger) define(s *Set, name string, def Def, nested bool, path []string) *Attr {
	attr := s.index[name]
	if attr == nil {
		attr = &Attr{Name: name, Defs: []Def{def}}
		if nested {
			attr.Set = newSet(def.Value.IsZero() && s.broken)
		}
		s.index[name] = attr
		s.Attrs = append(s.Attrs, attr)
		return attr
	}
	attr.Defs = append(attr.Defs, def)
	if nested && attr.Set != nil {
		return attr
	}
	if !s.broken {
		m.duplicates = append(m.duplicates, Duplicate{Path: append(path[:len(path):len(path)], name), First: attr.Defs[0], Def: def})
	}
	return nil
}

// entryNames returns the names an entry defines: the segments of a binding's
// path or the list of an inherit. It reports false for any other node and when
// a syntax error may have cut the names short, as in `a. = 1`.
func entryNames(entry syntax.Node) (syntax.AttrPath, bool) {
	field := "attrs"
	switch entry.Kind() {
	case "binding":
		field = "attrpath"
	case "inherit", "inherit_from":
	default:
		return nil, false
	}
	list := entry.ChildByFieldName(field)
	names := syntax.AttrPathOf(list)
	if len(names) == 0 || list.HasError() {
		return names, false
	}
	if entry.HasError() {
		value := entry.ChildByFieldName("expression")
		for _, child := range entry.NamedChildren() {
			if child.Kind() == "ERROR" && (field == "attrs" || value.IsZero() || child.StartByte() < value.StartByte()) {
				return names, false
			}
		}
	}
	return names, true
}

func defAt(entry syntax.Node, names syntax.AttrPath, i int) Def {
	def := Def{Name: names[i], Entry: entry}
	if entry.Kind() == "binding" && i == len(names)-1 {
		def.Value = entry.ChildByFieldName("expression")
	}
	return def
}
