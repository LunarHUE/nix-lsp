package rewrite

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxWiths bounds the withs one name is looked up in.
const maxWiths = 10

// place is what stands between a scope and the with that goes.
type place struct {
	// hidden is set when the first name of the environment may mean something else
	// here.
	hidden bool
	// with is the innermost with around the scope, and withs their number, not
	// counting the one that goes.
	with  *scopes.Scope
	withs int
}

// ReplaceWith removes the `with` whose keyword or environment is at a position and
// writes the environment before each name it provides. It refuses when the source
// of any name is not certain.
func ReplaceWith(tree *syntax.Tree, file *scopes.File, at syntax.Position, names Names) (Rewrite, bool) {
	s, ok := newSource(tree, at)
	if !ok || file == nil {
		return Rewrite{}, false
	}
	with := s.innermost(func(n syntax.Node) bool {
		return n.Kind() == "with_expression" && s.at <= n.ChildByFieldName("environment").EndByte()
	})
	env := with.ChildByFieldName("environment")
	i := slices.IndexFunc(file.Scopes, func(scope *scopes.Scope) bool {
		return scope.Kind == scopes.ScopeWith && scope.Env == env
	})
	if with.IsZero() || i < 0 {
		return Rewrite{}, false
	}
	var prefix string
	path, isPath := pathOf(unparen(env))
	if isPath {
		prefix = spell(path)
	}
	places := s.placesUnder(file, file.Scopes[i:], names)

	// inherited holds the names of every `inherit a b;`, by position.
	inherited := map[syntax.Position]*scopes.Binding{}
	for _, b := range file.Bindings {
		if b.Entry().Kind() == "inherit" {
			inherited[b.NameRange.Start] = b
		}
	}
	var edits []edit.Edit
	var clauses []syntax.Node
	moved := map[int]bool{} // the inherited names that need the environment
	for _, ref := range file.References {
		here, inside := places[ref.Scope]
		if !inside || ref.Target != nil {
			continue
		}
		if _, _, global := file.Dialect.Global(ref.Name); global {
			return Rewrite{}, false // a global in another release of Nix
		}
		switch provides(names, env, here, places, ref.Name) {
		case Unknown:
			return Rewrite{}, false
		case No:
			continue
		}
		start := tree.OffsetAt(ref.Range.Start)
		if ref.FromInherit {
			b := inherited[ref.Range.Start]
			if b == nil {
				return Rewrite{}, false
			}
			// `inherit (env) x;` looks env up inside a rec or let, not around it.
			here = places[b.DefScope]
			moved[start] = true
			if n := len(clauses); n == 0 || clauses[n-1] != b.Entry() {
				clauses = append(clauses, b.Entry())
			}
		} else {
			// `f or` applies f to a variable called or, but `env.f or` is a default.
			next := s.next(tree.OffsetAt(ref.Range.End))
			if string(s.text[next.Start:next.End]) == "or" || !syntax.IsPlainAttr(ref.Name) {
				return Rewrite{}, false
			}
			edits = append(edits, edit.Edit{Start: start, End: start, Text: prefix + "."})
		}
		if !isPath || here.hidden {
			return Rewrite{}, false
		}
	}
	for _, clause := range clauses {
		more, ok := s.inheritFrom(clause, moved, prefix)
		if !ok {
			return Rewrite{}, false
		}
		edits = append(edits, more...)
	}

	title := "Remove unused with"
	if len(edits) > 0 {
		title = "Write '" + prefix + ".' instead of 'with " + prefix + ";'"
	}
	head := s.next(env.EndByte()) // the ';'
	if s.hasComment(with.StartByte(), head.End) {
		return Rewrite{}, false
	}
	body := s.tokens()[s.tokenAt(head.End)].Start
	return s.rewrite(title, append(edits, edit.Edit{Start: with.StartByte(), End: body})...)
}

// placesUnder describes every scope from the with all[0] inwards. In all, a scope
// comes after its parent.
func (s *source) placesUnder(file *scopes.File, all []*scopes.Scope, names Names) map[*scopes.Scope]place {
	var root *scopes.Reference
	if path, ok := pathOf(unparen(all[0].Env)); ok {
		root = file.ReferenceAt(unparen(all[0].Env).Range().Start)
		if root == nil || root.Name != path[0] {
			root = nil
		}
	}
	places := map[*scopes.Scope]place{all[0]: {hidden: root == nil}}
	for _, scope := range all[1:] {
		p, inside := places[scope.Parent]
		if !inside {
			continue
		}
		if scope.Kind == scopes.ScopeWith {
			p.with = scope
			p.withs++
			if !p.hidden && root.Target == nil {
				p.hidden = names.Has(scope.Env, root.Name) != No
			}
		} else if root != nil {
			p.hidden = p.hidden || binds(scope, func(name string) bool { return name == root.Name })
		}
		places[scope] = p
	}
	return places
}

func binds(scope *scopes.Scope, match func(name string) bool) bool {
	return slices.ContainsFunc(scope.Bindings, func(b *scopes.Binding) bool { return match(b.Name) })
}

// provides reports whether the with that goes provides name at a place: it does
// when it has the name and no with inside it does.
func provides(names Names, env syntax.Node, at place, places map[*scopes.Scope]place, name string) Answer {
	if at.withs > maxWiths {
		return Unknown
	}
	for with := at.with; with != nil; with = places[with.Parent].with {
		switch names.Has(with.Env, name) {
		case Yes:
			return No
		case Unknown:
			return Unknown
		}
	}
	return names.Has(env, name)
}

// inheritFrom makes the moved names of an `inherit a b;` come from env. The other
// names stay in the clause, and the moved ones get their own.
func (s *source) inheritFrom(clause syntax.Node, moved map[int]bool, env string) ([]edit.Edit, bool) {
	attrs := clause.ChildByFieldName("attrs").NamedChildren()
	added := "inherit (" + env + ")"
	var edits []edit.Edit
	for _, attr := range attrs {
		if !moved[attr.StartByte()] {
			continue
		}
		start := attr.StartByte()
		if before := s.tokens()[s.tokenAt(start)-1]; before.Kind != syntax.TokenComment {
			start = before.End
		}
		edits = append(edits, edit.Edit{Start: start, End: attr.EndByte()})
		added += " " + attr.Text()
	}
	if len(edits) == len(attrs) {
		at := attrs[0].StartByte()
		return []edit.Edit{{Start: at, End: at, Text: "(" + env + ") "}}, true
	}
	target, ok := clause.EditTarget()
	if !ok {
		return nil, false
	}
	insert, ok := edit.InsertBinding(s.text, target, added+";")
	return append(edits, insert...), ok
}

// UseWith writes a list of three or more `env.name` as `with env; [ name ... ]`.
// It refuses when a name is bound around the list, because that would win over the
// with.
func UseWith(tree *syntax.Tree, file *scopes.File, at syntax.Position) (Rewrite, bool) {
	s, ok := newSource(tree, at)
	if !ok || file == nil {
		return Rewrite{}, false
	}
	list := s.innermost(func(n syntax.Node) bool { return n.Kind() == "list_expression" })
	elements := list.NamedChildren()
	if len(elements) < 3 {
		return Rewrite{}, false
	}
	var env string
	var edits []edit.Edit
	used := map[string]bool{}
	for i, element := range elements {
		path, ok := pathOf(element)
		if !ok || len(path) < 2 {
			return Rewrite{}, false
		}
		last := len(path) - 1
		if i == 0 {
			env = spell(path[:last])
		}
		attrs := element.ChildByFieldName("attrpath").NamedChildren()
		name := attrs[len(attrs)-1]
		_, _, global := file.Dialect.Global(path[last])
		if spell(path[:last]) != env || name.Kind() != "identifier" || !syntax.IsPlainAttr(path[last]) ||
			global || path[last] == "__curPos" || s.hasComment(element.StartByte(), name.StartByte()) {
			return Rewrite{}, false
		}
		used[path[last]] = true
		edits = append(edits, edit.Edit{Start: element.StartByte(), End: name.StartByte()})
	}
	ref := file.ReferenceAt(elements[0].Range().Start)
	if ref == nil {
		return Rewrite{}, false
	}
	for scope := ref.Scope; scope != nil; scope = scope.Parent {
		if binds(scope, func(name string) bool { return used[name] }) {
			return Rewrite{}, false
		}
	}

	open, end := "with "+env+"; ", ""
	switch list.Parent().Kind() {
	case "source_code", "binding", "parenthesized_expression", "interpolation", "formal", "function_expression",
		"let_expression", "with_expression", "assert_expression", "if_expression", "inherit_from":
		// `in[` and `x:[` need no space, but `inwith` is a name and `x:with` a URI.
		if i := s.tokenAt(list.StartByte()) - 1; i >= 0 {
			before := s.tokens()[i]
			if before.End == list.StartByte() && (before.Kind == syntax.TokenIdent || s.text[before.Start] == ':') {
				open = " " + open
			}
		}
	default:
		open, end = "("+open, ")"
	}
	edits = append(edits, edit.Edit{Start: list.StartByte(), End: list.StartByte(), Text: open})
	if end != "" {
		edits = append(edits, edit.Edit{Start: list.EndByte(), End: list.EndByte(), Text: end})
	}
	return s.rewrite("Use 'with "+env+";'", edits...)
}
