package datadiag

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// IsModule reports whether the option diagnostics would check this file. Completion
// asks, so that it offers option names in exactly the files they judge.
func IsModule(tree *syntax.Tree, index *options.Index) bool {
	if tree == nil || index == nil {
		return false
	}
	_, gated := gatherModuleBindings(tree, index)
	return gated
}
