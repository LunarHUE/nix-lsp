package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// assignedpath.go finds where a value goes by climbing from it.

// maxAssignHops bounds a climb, so that the work of many grows with the size of the
// file and not with its nesting.
const maxAssignHops = 64

// assignWrappers are the lib functions that hand their last argument on as the value
// of an option, with the number of arguments they take.
var assignWrappers = map[string]int{
	"mkIf": 2, "mkDefault": 1, "mkForce": 1, "mkOverride": 2, "mkOrder": 2, "mkBefore": 1,
	"mkAfter": 1, "mkMerge": 1, "optionals": 2, "optionalAttrs": 2,
}

// assigned reports whether n is the last argument of a wrapper, and which one.
func assigned(n syntax.Node) (call syntax.Node, name string, ok bool) {
	call = n.Parent()
	_, argument, isCall := syntax.Application(call)
	if !isCall || argument != n {
		return syntax.Node{}, "", false
	}
	function, args := Call(call)
	name = calledName(function)
	return call, name, name != "" && assignWrappers[name] == len(args)
}

// AssignedPath returns the attribute path that the value of n is assigned to, from the
// nearest place that the file cannot see past, such as a function body, and the node at
// that place. It returns no node when a name is computed, or n is no attribute value at
// all. steps counts the nodes it looks at.
func AssignedPath(n syntax.Node, steps *int) (path []string, stop syntax.Node) {
	for range maxAssignHops {
		*steps++
		parent := n.Parent()
		switch parent.Kind() {
		case "parenthesized_expression":
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != n {
				return nil, syntax.Node{}
			}
		case "if_expression":
			if parent.ChildByFieldName("condition") == n {
				return nil, syntax.Node{}
			}
		case "apply_expression", "binary_expression":
			if _, _, ok := assigned(n); ok {
				break
			}
			switch parent.ChildByFieldName("operator").Text() {
			case "++":
			case "//":
				if parent.ChildByFieldName("right") != n {
					return reversed(path), parent // the other side may replace it
				}
			default:
				return reversed(path), parent
			}
		case "list_expression":
			outer := parent
			for outer.Parent().Kind() == "parenthesized_expression" {
				outer = outer.Parent()
			}
			if _, name, ok := assigned(outer); !ok || name != "mkMerge" {
				return reversed(path), parent
			}
		case "binding":
			names, ok := syntax.StaticPath(parent.ChildByFieldName("attrpath"))
			set := parent.Parent().Parent()
			if !ok || set.Kind() != "attrset_expression" && set.Kind() != "rec_attrset_expression" {
				return nil, syntax.Node{}
			}
			slices.Reverse(names)
			path = append(path, names...)
			parent = set
		default:
			return reversed(path), parent
		}
		n = parent
	}
	return nil, syntax.Node{}
}

// SetOfName returns the set that has a binding with name in its attribute path, or no
// node if name is anything else.
func SetOfName(name syntax.Node) syntax.Node {
	n := name.Parent()
	if n.Kind() == "string_expression" {
		n = n.Parent()
	}
	if n.Kind() != "attrpath" || n.Parent().Kind() != "binding" {
		return syntax.Node{}
	}
	return n.Parent().Parent().Parent()
}

func reversed(path []string) []string {
	slices.Reverse(path)
	return path
}
