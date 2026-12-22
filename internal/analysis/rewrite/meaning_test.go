package rewrite

import (
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// meanings spells out what every use of a name in the file stands for: the scope
// that binds it, and the attributes selected from there. `with p; a`, `p.a` and
// the a of `inherit (p) a;` all mean the same. The environments of withs are left
// out, because they show in the names they provide.
func meanings(tree *syntax.Tree, file *scopes.File, names Names) []string {
	m := &meaning{file: file, names: names, refs: map[syntax.Position]*scopes.Reference{}, scopes: map[*scopes.Scope]int{}}
	for _, ref := range file.References {
		m.refs[ref.Range.Start] = ref
	}
	for _, scope := range file.Scopes {
		if scope.Kind != scopes.ScopeWith {
			m.scopes[scope] = len(m.scopes)
		}
	}
	var all []string
	told := map[int]bool{} // the names whose meaning is already in all
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "with_expression":
			env := unparen(n.ChildByFieldName("environment"))
			if _, ok := pathOf(env); ok {
				told[env.StartByte()] = true
			}
		case "inherit":
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				all = append(all, m.at(attr))
			}
		case "inherit_from":
			if from, ok := m.path(n.ChildByFieldName("expression")); ok {
				for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
					name, _ := syntax.StaticName(attr)
					all = append(all, from+"."+name)
				}
				told[n.ChildByFieldName("expression").StartByte()] = true
			}
		case "variable_expression":
			if !told[n.StartByte()] {
				all = append(all, m.at(n))
			}
		case "select_expression":
			base := n.ChildByFieldName("expression")
			path, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
			if ok && base.Kind() == "variable_expression" && !told[n.StartByte()] {
				told[n.StartByte()] = true
				all = append(all, strings.Join(append([]string{m.at(base)}, path...), "."))
			}
		}
		return true
	})
	slices.Sort(all)
	return all
}

type meaning struct {
	file   *scopes.File
	names  Names
	refs   map[syntax.Position]*scopes.Reference
	scopes map[*scopes.Scope]int
}

// path is what a variable or a plain select stands for.
func (m *meaning) path(n syntax.Node) (string, bool) {
	path, ok := pathOf(n)
	if !ok {
		return "", false
	}
	return strings.Join(append([]string{m.at(n)}, path[1:]...), "."), true
}

// at is what the name that starts where n starts stands for.
func (m *meaning) at(n syntax.Node) string {
	ref := m.refs[n.Range().Start]
	if ref == nil {
		return "not a name: " + n.Text()
	}
	if ref.Target != nil {
		return fmt.Sprintf("%s@%d", ref.Name, m.scopes[ref.Target.DefScope])
	}
	for s := ref.Scope; s != nil; s = s.Parent {
		if s.Kind != scopes.ScopeWith {
			continue
		}
		switch env := unparen(s.Env); m.names.Has(s.Env, ref.Name) {
		case Yes:
			from, ok := m.path(env)
			if !ok {
				from = envText(env)
			}
			return from + "." + ref.Name
		case Unknown:
			return ref.Name + " may be from " + envText(env)
		}
	}
	return ref.Name + " is undefined"
}

// envText names an environment that is no path. The argument of a function is left
// out, because a rewrite inside it changes the text but not where names come from.
func envText(env syntax.Node) string {
	for env.Kind() == "apply_expression" {
		env = env.ChildByFieldName("function")
	}
	return env.Text()
}

// sameMeaning compares the meanings before and after a rewrite. The names inside an
// unused environment go away with it.
func sameMeaning(r Rewrite, before, after []string) bool {
	if r.Title != "Remove unused with" {
		return slices.Equal(before, after)
	}
	i := 0
	for _, name := range before {
		if i < len(after) && after[i] == name {
			i++
		}
	}
	return i == len(after)
}
