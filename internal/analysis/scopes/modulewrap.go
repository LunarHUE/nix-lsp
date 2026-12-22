package scopes

import (
	"maps"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// modulewrap.go reads moduleWrappers from a syntax tree. completionframe.go, which has
// the list, reads it from tokens.

// ModuleWrapper reports whether name is a function of the module system that marks a
// definition, such as mkIf, and how many arguments come before the definition.
func ModuleWrapper(name string) (before int, ok bool) {
	before, ok = moduleWrappers[name]
	return before, ok
}

// ModuleWrappers returns the names that ModuleWrapper knows.
func ModuleWrappers() []string { return slices.Sorted(maps.Keys(moduleWrappers)) }

// wrappedBy returns the outermost call that stands for value because of the function
// that value is an argument of, or a zero node. value may also be an element of the
// list that mkMerge takes.
func wrappedBy(value syntax.Node) syntax.Node {
	parent := value.Parent()
	merged := parent.Kind() == "list_expression"
	if merged {
		value, parent = parent, parent.Parent()
		for parent.Kind() == "parenthesized_expression" {
			value, parent = parent, parent.Parent()
		}
	}
	function, argument, ok := syntax.Application(parent)
	if !ok || argument != value {
		return syntax.Node{}
	}
	args := 0
	for {
		function = syntax.Unwrap(function)
		inner, _, ok := syntax.Application(function)
		if !ok {
			break
		}
		function = inner
		args++
	}
	name := calledName(function)
	if before, ok := moduleWrappers[name]; !ok || before != args || merged != (name == "mkMerge") {
		return syntax.Node{}
	}
	return parent
}

// calledName returns the last name of `mkIf` or `lib.mkIf`.
func calledName(function syntax.Node) string {
	switch function.Kind() {
	case "variable_expression":
		return function.Text()
	case "select_expression":
		if names := function.ChildByFieldName("attrpath").NamedChildren(); len(names) > 0 {
			name, _ := syntax.StaticName(names[len(names)-1])
			return name
		}
	}
	return ""
}
