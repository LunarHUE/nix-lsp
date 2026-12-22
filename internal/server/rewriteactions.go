package server

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rewrite"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// kindRewrite is the kind of every rewrite. None of them moves code to a new
// binding or puts a value in place of its name, so none is an extract or an inline.
const kindRewrite = "refactor.rewrite"

// rewriteActions returns the other ways to write the code at pos. It uses the
// package data only when that is loaded already.
func (h *Handler) rewriteActions(doc *document, file *scopes.File, pos syntax.Position) []CodeAction {
	names := rewrite.Known{File: file}
	if data := doc.snap.flakeOf(doc.path).Packages; data != nil {
		names.Packages = func() *packages.Index { return data.Index }
	}
	var actions []CodeAction
	for _, found := range rewrite.At(doc.tree, file, pos, names) {
		actions = append(actions, CodeAction{Title: found.Title, Kind: kindRewrite, Edit: h.editFor(doc, found.Edits)})
	}
	return actions
}

// rewriteRequested reports whether an editor that asks only for some kinds, or for
// all of them, asks for kindRewrite.
func rewriteRequested(only []string) bool {
	return len(only) == 0 || slices.ContainsFunc(only, func(kind string) bool {
		return kind == "" || kind == kindRewrite || strings.HasPrefix(kindRewrite, kind+".")
	})
}
