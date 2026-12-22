package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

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
	paths := newBindingPaths(repair.Tree)
	for _, d := range repair.Diagnostics() {
		offset := repair.Tree.OffsetAt(repair.MapPosition(d.Range.Start))
		errors = append(errors, SyntaxError{Diagnostic: d, Path: paths.at(offset)})
	}
	return errors
}

// bindingPaths finds the option paths around offsets. It keeps the way down to
// the last offset, so that many errors deep in one expression do not each start
// at the root.
type bindingPaths struct {
	offset int
	around []pathStep // from the root inwards
	path   []string   // the names of all bindings in around
}

type pathStep struct {
	node syntax.Node
	// innermost is the last binding on the way to node, or the root.
	innermost syntax.Node
	names     int // how much of path is written up to node
}

func newBindingPaths(tree *syntax.Tree) *bindingPaths {
	root := tree.Root()
	return &bindingPaths{around: []pathStep{{node: root, innermost: root}}}
}

// at joins the attribute paths of every binding around offset. The end of a
// binding counts, because that is where a missing ';' is reported. It returns nil
// when no binding is there, a name is dynamic, a `let` defines one of the
// bindings, or the way there or the innermost binding holds a syntax error.
func (p *bindingPaths) at(offset int) []string {
	// A node that goes on after offset is on the way to it. One that ends there may
	// not be, since the next node can start at the same place.
	for last := len(p.around) - 1; last > 0 && (offset < p.offset || offset >= p.around[last].node.EndByte()); last-- {
		p.around = p.around[:last]
	}
	p.offset = offset
	for {
		step := p.around[len(p.around)-1]
		next := childAt(step.node, offset)
		switch {
		case next.IsZero():
			if step.names == 0 || step.innermost.HasError() {
				return nil
			}
			return slices.Clone(p.path[:step.names])
		case next.Kind() == "ERROR", next.Kind() == "binding_set" && step.node.Kind() == "let_expression":
			return nil
		case next.Kind() == "binding":
			names, ok := staticAttrpathSegments(next.ChildByFieldName("attrpath"))
			if !ok {
				return nil
			}
			p.path = append(p.path[:step.names], names...)
			step.innermost, step.names = next, len(p.path)
		}
		step.node = next
		p.around = append(p.around, step)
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
