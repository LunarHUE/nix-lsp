package server

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passednames.go reads the names that `name: import (dir + "/${name}")` is used with. If
// the code spells all of them, it is clear which files the function loads.

// buildsOther reports whether the path at n has one value, which is never a name that
// makes the path lead to one of targets.
func buildsOther(names *scopes.File, tree *syntax.Tree, n syntax.Node, targets []string) bool {
	var value syntax.Node
	values, end := 0, ""
	for _, part := range n.NamedChildren() {
		if part.Kind() == "interpolation" {
			value, end = part.ChildByFieldName("expression"), ""
			values++
		} else {
			end += part.Text()
		}
	}
	if values != 1 {
		return false
	}
	known, ok := knownNames(names, tree, value)
	return ok && !slices.ContainsFunc(known, func(name string) bool {
		return slices.ContainsFunc(targets, func(target string) bool { return strings.HasSuffix(target, strings.TrimLeft(name+end, "./")) })
	})
}

// knownNames returns all strings that value, the parameter of a function in the file,
// can be, or what they end with.
func knownNames(names *scopes.File, tree *syntax.Tree, value syntax.Node) (known []string, ok bool) {
	value = syntax.Unwrap(value)
	r := names.ReferenceAt(value.Range().Start)
	if value.Kind() != "variable_expression" || r == nil || r.Target == nil || r.Target.Kind != scopes.Param {
		return nil, false
	}
	at := r.Target.DefScope.Range
	function := outOfParens(tree.ExpressionSpanning(tree.OffsetAt(at.Start), tree.OffsetAt(at.End)))
	uses := []syntax.Node{function}
	if b, named := names.NamedUses(tree, function); b != nil {
		if b.Kind != scopes.LetBinding || len(b.Var.Defs) != 1 {
			return nil, false
		}
		uses = named
	}
	for _, use := range uses {
		use = outOfParens(use)
		called, argument, ok := syntax.Application(use.Parent())
		if !ok {
			return nil, false
		}
		given := []syntax.Node{argument}
		if argument == use {
			arguments := argumentsAfter(use.Parent())
			if !isMap(names, called) || len(arguments) == 0 {
				return nil, false
			}
			list := syntax.Unwrap(localValue(names, syntax.Unwrap(arguments[0])))
			if ending, ok := filteredEnding(names, list); ok {
				known = append(known, ending)
				continue
			}
			if list.Kind() != "list_expression" {
				return nil, false
			}
			given = list.NamedChildren()
		}
		for _, n := range given {
			if n = syntax.Unwrap(n); n.Kind() == "comment" {
				continue
			}
			name, ok := syntax.StaticName(n)
			if !ok || n.Kind() != "string_expression" {
				return nil, false
			}
			known = append(known, name)
		}
	}
	return known, true
}

// filteredEnding returns what every string in list ends with, if the list is
// `lib.filter (name: lib.hasSuffix ".nix" name) names`.
func filteredEnding(names *scopes.File, list syntax.Node) (string, bool) {
	filtered, _, ok := syntax.Application(list)
	if !ok {
		return "", false
	}
	filter, test, ok := syntax.Application(syntax.Unwrap(filtered))
	if !ok || !isFunction(names, filter, "filter") {
		return "", false
	}
	test = syntax.Unwrap(test)
	if test.Kind() != "function_expression" {
		return endingOf(names, test)
	}
	tests := []syntax.Node{test.ChildByFieldName("body")}
	for len(tests) > 0 {
		n := syntax.Unwrap(tests[0])
		tests = tests[1:]
		if n.Kind() == "binary_expression" && n.ChildByFieldName("operator").Text() == "&&" {
			tests = append(tests, n.ChildByFieldName("left"), n.ChildByFieldName("right"))
			continue
		}
		half, of, ok := syntax.Application(n)
		if of = syntax.Unwrap(of); !ok || of.Kind() != "variable_expression" {
			continue
		}
		r := names.ReferenceAt(of.Range().Start)
		if r == nil || r.Target == nil || r.Target.Kind != scopes.Param || r.Target.DefScope.Range != test.Range() {
			continue
		}
		if ending, ok := endingOf(names, syntax.Unwrap(half)); ok {
			return ending, true
		}
	}
	return "", false
}

// endingOf returns the ending that the function `lib.hasSuffix ".nix"` tests for.
func endingOf(names *scopes.File, test syntax.Node) (string, bool) {
	function, ending, ok := syntax.Application(test)
	if ending = syntax.Unwrap(ending); !ok || ending.Kind() != "string_expression" || !isFunction(names, function, "hasSuffix") {
		return "", false
	}
	return syntax.StaticName(ending)
}

// readsOthers reports whether the file lists folder only to load files from it by paths
// that start with the literal folder. mentionsOf has those paths, and buildsOther says
// what they lead to.
func readsOthers(names *scopes.File, tree *syntax.Tree, source, folder string) bool {
	built, other := false, false
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "path_expression" {
			return true
		}
		ref, static := imports.RefOf(n)
		if !static {
			built = built || strings.HasPrefix(filepath.Join(filepath.Dir(source), filepath.FromSlash(n.Text())), folder+string(filepath.Separator))
			return true
		}
		if filepath.Join(filepath.Dir(source), filepath.FromSlash(ref.Literal)) != folder {
			return true
		}
		n = outOfParens(n)
		if function, argument, ok := syntax.Application(n.Parent()); ok && argument == n && takesSources(names, function) {
			return true
		}
		parent := n.Parent()
		if parent.Kind() == "binary_expression" && parent.ChildByFieldName("operator").Text() == "+" && parent.ChildByFieldName("left") == n {
			built = true
		} else {
			other = true
		}
		return true
	})
	return built && !other
}
