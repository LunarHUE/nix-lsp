package scopes

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// SyntaxError is a syntax diagnostic and the option path it sits under. It holds
// no tree, so it is cheap to keep.
type SyntaxError struct {
	syntax.Diagnostic
	// Path is the option path being written where the error is, outermost name
	// first. It is nil when that is not certain.
	Path []string
}

// SyntaxErrors returns the syntax errors of the file repair started from. The
// paths come from the repaired tree, where bindings nest as the user meant them.
func SyntaxErrors(repair *syntax.RepairResult) []SyntaxError {
	var errors []SyntaxError
	for _, d := range repair.Diagnostics() {
		offset := repair.Tree.OffsetAt(repair.MapPosition(d.Range.Start))
		errors = append(errors, SyntaxError{Diagnostic: d, Path: bindingPathAt(repair.Tree, offset)})
	}
	return errors
}

// bindingPathAt joins the attribute paths of every binding around offset. The end
// of a binding counts, because that is where a missing ';' is reported. It
// returns nil when no binding is there, a name is dynamic, a `let` defines one of
// the bindings, or the way there or the innermost binding holds a syntax error.
func bindingPathAt(tree *syntax.Tree, offset int) []string {
	var path []string
	node := tree.Root()
	innermost := node
	for {
		next := childAt(node, offset)
		switch {
		case next.IsZero():
			if innermost.HasError() {
				return nil
			}
			return path
		case next.Kind() == "ERROR", next.Kind() == "binding_set" && node.Kind() == "let_expression":
			return nil
		case next.Kind() == "binding":
			names, ok := staticAttrpathSegments(next.ChildByFieldName("attrpath"))
			if !ok {
				return nil
			}
			path = append(path, names...)
			innermost = next
		}
		node = next
	}
}

// childAt returns the child of node that offset is inside, or else the one that
// ends there. Comments do not count.
func childAt(node syntax.Node, offset int) syntax.Node {
	var found syntax.Node
	for _, child := range node.ChildrenTouching(offset) {
		if child.Kind() != "comment" {
			found = child
		}
	}
	return found
}
