package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/memo"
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

func (h *Handler) mistakes(ctx context.Context, engine *memo.Engine, fileID string) []mistakes.Finding {
	tree, err := facts.ParseTree(ctx, engine, fileID)
	if err != nil || tree == nil {
		return nil
	}
	file, err := facts.Scopes(ctx, engine, fileID)
	if err != nil {
		return nil
	}
	return findMistakes(tree, file, h.options.Snapshot())
}

func appendMistakes(dst []syntax.Diagnostic, found []mistakes.Finding) []syntax.Diagnostic {
	for _, f := range found {
		dst = append(dst, f.Diagnostic)
	}
	return dst
}

// mistakeActions returns the quick fixes for the mistakes in the requested range.
func (h *Handler) mistakeActions(ctx context.Context, fileID, uri string, requested syntax.Range) []CodeAction {
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
	var actions []CodeAction
	for _, f := range h.mistakes(ctx, h.memo, fileID) {
		if len(f.Edits) > 0 && rangesOverlap(f.Range, requested) {
			actions = appendEditAction(ctx, actions, f.Title, f.Diagnostic, tree, uri, f.Edits)
		}
	}
	return actions
}
