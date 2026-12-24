package syntax

import "strings"

// shape.go reads the shapes every analysis needs: what a file or a wrapped
// expression amounts to, and the names in an attribute path.

// Body returns the file's top-level expression, skipping comments, or a zero
// node for an empty file.
func (t *Tree) Body() Node {
	for _, child := range t.Root().NamedChildren() {
		return child
	}
	return Node{}
}

// Unwrap strips the wrappers that pass a value through unchanged: parentheses
// and the bodies of let, with and assert. A function is not one of them, because
// its body is a value only once the function is applied.
func Unwrap(n Node) Node {
	for {
		field := "body"
		switch n.Kind() {
		case "parenthesized_expression":
			field = "expression"
		case "let_expression", "with_expression", "assert_expression":
		default:
			return n
		}
		inner := n.ChildByFieldName(field)
		if inner.IsZero() {
			return n
		}
		n = inner
	}
}

// StaticName returns the name an attribute path segment or inherit entry spells,
// or ok=false when it is computed. See AttrName.Static.
func StaticName(n Node) (name string, ok bool) {
	return AttrName{n}.Static()
}

// StaticPath returns the names of every segment of an attrpath, or ok=false
// when it has none or one of them is computed.
func StaticPath(attrpath Node) (path []string, ok bool) {
	return AttrPathOf(attrpath).Static()
}

// Selections returns the expressions that select an attribute called name, whatever they
// select it from, as in `pkgs.${x}.name`.
func (t *Tree) Selections(name string) (found []Node) {
	t.Walk(func(n Node) bool {
		if n.Kind() == "select_expression" {
			if path := n.ChildByFieldName("attrpath").Text(); path == name || strings.HasSuffix(path, "."+name) {
				found = append(found, n)
			}
		}
		return true
	})
	return found
}

// Application returns the function and argument of a function application, which
// is `f x` or one of the pipes `x |> f` and `f <| x`.
func Application(n Node) (function, argument Node, ok bool) {
	switch n.Kind() {
	case "apply_expression":
		return n.ChildByFieldName("function"), n.ChildByFieldName("argument"), true
	case "binary_expression":
		left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		switch n.ChildByFieldName("operator").Text() {
		case "|>":
			return right, left, true
		case "<|":
			return left, right, true
		}
	}
	return Node{}, Node{}, false
}
