package server

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// maybeArgument reports whether the name at offset can be that of an argument, like
// name in `f { name = 1; }`. It may be wrong when it says yes. It saves argumentHover
// from reading the tokens of the whole file for any other name.
func maybeArgument(tree *syntax.Tree, offset int) bool {
	if tree.Root().HasError() {
		return true // the tree may lack the call
	}
	called, found := false, false
	tree.WalkNear(offset, offset, func(n syntax.Node) bool {
		_, _, call := syntax.Application(n)
		called = called || call
		found = found || called && n.Kind() == "attrpath"
		return !found
	})
	return found
}
