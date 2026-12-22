package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// datasetDiagnostics returns the unknown-option, option-type and unknown-package
// diagnostics of tree. It asks for the packages only if tree names one.
//
// Error recovery can reparent nodes and make a wrong option path, so a broken tree
// gets none.
func datasetDiagnostics(tree *syntax.Tree, data *dataset.Snapshot[*options.Index], loadPackages func() *dataset.Snapshot[*packages.Index]) []datadiag.Diagnostic {
	if tree.Root().HasError() {
		return nil
	}
	var found []datadiag.Diagnostic
	if data != nil && data.ID.Exact {
		found = datadiag.OptionDiagnostics(tree, data.Index)
		found = append(found, datadiag.OptionTypeDiagnostics(tree, data.Index)...)
	}
	return append(found, datadiag.PackageDiagnostics(tree, loadPackages)...)
}

// datasetCodeActions offers one "Change to '<name>'" quick fix for each
// suggestion of a dataset diagnostic that overlaps the requested range.
func (h *Handler) datasetCodeActions(ctx context.Context, doc *document, requested syntax.Range) []CodeAction {
	var actions []CodeAction
	for _, d := range datasetDiagnostics(doc.tree, h.options.Snapshot(), h.packages.Snapshot) {
		if !rangesOverlap(d.Range, requested) {
			continue
		}
		start, end := doc.tree.OffsetAt(d.Range.Start), doc.tree.OffsetAt(d.Range.End)
		for _, text := range d.Suggestions {
			edits := []edit.Edit{{Start: start, End: end, Text: text}}
			actions = appendEditAction(ctx, actions, "Change to '"+text+"'", d.Diagnostic, doc.tree, doc.uri, edits)
		}
	}
	return actions
}
