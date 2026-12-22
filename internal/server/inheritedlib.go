package server

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxInherits bounds the steps through `inherit (x) y;`, which can form a circle.
const maxInherits = 8

// libraryPath is LibPath for a name that an inherit takes from somewhere, too. That
// covers `inherit (nixpkgs) lib;`, where nixpkgs alone says nothing about its lib.
func libraryPath(tree *syntax.Tree, file *scopes.File, base syntax.Node, names []string) ([]string, bool) {
	for range maxInherits {
		if path, ok := file.LibPath(base, names...); ok {
			return path, true
		}
		if base = syntax.Unwrap(base); base.Kind() != "variable_expression" {
			return nil, false
		}
		ref := file.ReferenceAt(base.Range().Start)
		if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.InheritEntry {
			return nil, false
		}
		source, name, ok := inheritFromTargetAt(tree, ref.Target.NameRange.Start)
		if !ok {
			return nil, false
		}
		base, names = source, slices.Concat(name, names)
	}
	return nil, false
}

// inheritedLibraryName returns the path below lib of the name at pos, and its range.
func inheritedLibraryName(tree *syntax.Tree, file *scopes.File, pos syntax.Position) ([]string, syntax.Range, bool) {
	base, names, ok := inheritFromTargetAt(tree, pos)
	if !ok {
		base, names, ok = selectTargetAt(tree, pos)
	}
	if !ok {
		if base = nameAt(tree, file, pos); base.IsZero() {
			return nil, syntax.Range{}, false
		}
	}
	path, ok := libraryPath(tree, file, base, names)
	return path, wordAt(tree, pos), ok && len(path) > 0
}

// wordAt returns the range of the smallest part of the code at pos.
func wordAt(tree *syntax.Tree, pos syntax.Position) syntax.Range {
	r := syntax.Range{Start: pos, End: pos}
	tree.Walk(func(n syntax.Node) bool {
		here := rangeContainsPosition(n.Range(), pos)
		if here {
			r = n.Range()
		}
		return here
	})
	return r
}
