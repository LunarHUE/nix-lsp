package syntax

import "sort"

// ExpressionSpanning returns the outermost node below the root that covers exactly
// the bytes from start to end. It is zero when that node is part of a syntax error.
func (t *Tree) ExpressionSpanning(start, end int) Node {
	root := t.Root()
	if root.IsZero() {
		return Node{}
	}
	// Starts never decrease in depth-first order, so the last node that starts here
	// is below every other that does.
	last := sort.Search(len(root.nodes), func(i int) bool { return int(root.nodes[i].start) > start }) - 1
	if last < 0 {
		return Node{}
	}
	found := Node{}
	for node := (Node{root.source, int32(last)}); !node.Parent().IsZero(); node = node.Parent() {
		switch {
		case node.Kind() == "ERROR":
			return Node{}
		case node.StartByte() == start && node.EndByte() == end && node.isNamed():
			found = node
		}
	}
	if root.Kind() == "ERROR" {
		return Node{}
	}
	return found
}
