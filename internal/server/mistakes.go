package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// findMistakes returns the common mistakes in tree. A broken tree has none,
// because error recovery can move code to another place. data may be nil.
func findMistakes(tree *syntax.Tree, file *scopes.File, data *dataset.Snapshot[*options.Index]) []mistakes.Finding {
	if tree == nil || tree.Root().HasError() {
		return nil
	}
	var opts mistakes.Options
	if data != nil && data.Index != nil {
		opts = mistakes.Options{Module: datadiag.IsModule(tree, data.Index), Data: data.Index}
	}
	return mistakes.Check(tree, file, opts)
}

// mistakeActions returns the quick fixes for the mistakes in the requested range.
func (h *Handler) mistakeActions(ctx context.Context, doc *document, requested syntax.Range) []CodeAction {
	checks, err := h.check(ctx, doc)
	if err != nil {
		return nil // ctx is done
	}
	return findingActions(ctx, doc, checks.mistakes, requested)
}

// findingActions returns the quick fixes of those of found in the requested range.
func findingActions(ctx context.Context, doc *document, found []mistakes.Finding, requested syntax.Range) []CodeAction {
	var actions []CodeAction
	for _, f := range found {
		if len(f.Edits) > 0 && rangesOverlap(f.Range, requested) {
			actions = appendEditAction(ctx, actions, f.Title, f.Diagnostic, doc.tree, doc.uri, f.Edits)
		}
	}
	return actions
}
