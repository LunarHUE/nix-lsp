package drvattrs

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Call is a place in the literal arguments of a builder.
type Call struct {
	// Builder is the name to pass to Hover and Complete. Variants share one name:
	// mkShellNoCC gives mkShell, and pkg.overrideAttrs gives overrideAttrs.
	Builder string
	// Path leads from the argument set to the attribute the position is in, such as
	// ["meta", "license"], or to a set when the position is between its attributes.
	Path []string
	// Set has the other names in the set around the position.
	Set []string
	// OnName reports that the position is on the last name of Path as it is written,
	// not in its value.
	OnName bool
	// Name is where that name is, when OnName is set.
	Name syntax.Range
}

// At returns the innermost builder call whose literal arguments hold pos. It gives
// no answer in a set that is not part of those arguments, such as one in a list.
func At(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (Call, bool) {
	set, path, name, ok := enclosingSet(nodeAt(tree, tree.OffsetAt(pos)), pos)
	if !ok {
		return Call{}, false
	}
	builder, root, above, ok := finder{tree, file}.call(set)
	if !ok {
		return Call{}, false
	}
	call := Call{Builder: builder, Path: append(above, path...), OnName: name != syntax.Range{}, Name: name}
	if len(path) == 0 {
		call.Set = setNames(root, call.Path, "")
	} else {
		last := len(call.Path) - 1
		call.Set = setNames(root, call.Path[:last], call.Path[last])
	}
	return call, true
}

func isSet(n syntax.Node) bool {
	return n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression"
}

// nodeAt returns the innermost node at offset. Where two meet, the one that starts
// there wins.
func nodeAt(tree *syntax.Tree, offset int) syntax.Node {
	return descend(tree, func(child syntax.Node) bool {
		return child.StartByte() <= offset && offset <= child.EndByte()
	})
}

// descend goes from the root to the last child that holds accepts, as far as it can.
// Node.ChildrenTouching would look through all levels below at every step.
func descend(tree *syntax.Tree, holds func(child syntax.Node) bool) syntax.Node {
	n := tree.Root()
	for next := n; !next.IsZero(); {
		n, next = next, syntax.Node{}
		for _, child := range n.NamedChildrenWithComments() {
			if holds(child) {
				next = child
			}
		}
	}
	return n
}

// container returns the set or let that holds a binding.
func container(entry syntax.Node) syntax.Node {
	n := entry.Parent()
	for n.Kind() == "binding_set" {
		n = n.Parent()
	}
	return n
}

// enclosingSet returns the innermost set around n, and the path in it to the
// attribute that n is part of. The path ends with the name at pos, if there is one.
func enclosingSet(n syntax.Node, pos syntax.Position) (set syntax.Node, path []string, name syntax.Range, ok bool) {
	for ; !n.IsZero(); n = n.Parent() {
		field := "attrs"
		switch n.Kind() {
		case "attrset_expression", "rec_attrset_expression":
			return n, nil, name, true
		case "binding":
			field = "attrpath"
		case "inherit", "inherit_from":
		default:
			continue
		}
		set = container(n)
		if !isSet(set) {
			continue // a let in the value of some attribute
		}
		names := syntax.AttrPathOf(n.ChildByFieldName(field))
		i := names.IndexAt(pos)
		if i >= 0 {
			name = names[i].Range()
		}
		switch {
		case field == "attrs" && i < 0:
			return syntax.Node{}, nil, name, false
		case field == "attrs":
			names = names[i : i+1]
		case i >= 0:
			names = names[:i+1]
		}
		path, ok = names.Static()
		return set, path, name, ok
	}
	return syntax.Node{}, nil, name, false
}

// call returns the builder that set is an argument of, or that it is nested in the
// argument of. root is the whole argument and path leads from there to set.
func (f finder) call(set syntax.Node) (builder string, root syntax.Node, path []string, ok bool) {
	for {
		value, parent, functions := outer(set)
		if function, argument, ok := syntax.Application(parent); ok && argument == value {
			slices.Reverse(path)
			builder = f.builder(function, set, functions)
			return builder, set, path, builder != ""
		}
		if parent.Kind() != "binding" || functions > 0 {
			return "", syntax.Node{}, nil, false
		}
		names, static := syntax.StaticPath(parent.ChildByFieldName("attrpath"))
		if set = container(parent); !static || !isSet(set) {
			return "", syntax.Node{}, nil, false
		}
		slices.Reverse(names)
		path = append(path, names...)
	}
}

// outer climbs from a set to the whole value it is, or is a part of: through the
// wrappers that syntax.Unwrap strips, `//`, lib.optionalAttrs and functions, which
// it counts. parent is what holds that value.
func outer(set syntax.Node) (value, parent syntax.Node, functions int) {
	value = set
	for {
		parent = value.Parent()
		switch parent.Kind() {
		case "parenthesized_expression":
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != value {
				return value, parent, functions
			}
		case "function_expression":
			if parent.ChildByFieldName("body") != value {
				return value, parent, functions
			}
			functions++
		case "binary_expression":
			if parent.ChildByFieldName("operator").Text() != "//" {
				return value, parent, functions
			}
		case "apply_expression":
			inner, _, ok := syntax.Application(parent.ChildByFieldName("function"))
			if !ok || lastName(inner) != "optionalAttrs" {
				return value, parent, functions
			}
		default:
			return value, parent, functions
		}
		value = parent
	}
}

// setNames returns the names defined in the set at path below root, except one.
func setNames(root syntax.Node, path []string, except string) []string {
	set := attrset.Of(root)
	if len(path) > 0 {
		attr, rest := set.Lookup(path)
		if len(rest) > 0 {
			return nil
		}
		set = attr.Set
	}
	if set == nil {
		return nil
	}
	var names []string
	for _, attr := range set.Attrs {
		if attr.Name != except {
			names = append(names, attr.Name)
		}
	}
	return names
}
