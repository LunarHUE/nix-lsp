package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/memo"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// datadiag.go wires the dataset-backed diagnostics (unknown-option and
// unknown-package) into the server. Unlike the memoized static diagnostics these
// depend on the loaded index identity, not file content alone, so they cannot live
// in the FileDiagnostics fact: they are appended where diagnostics are assembled
// for publishing (computeFileDiagnostics), and a fresh index publish re-runs that
// path for every open document via refreshOpenDiagnostics.

// datasetDiagnostics computes the unknown-option, option-type and unknown-package
// diagnostics for the file at fileID, with their suggested replacements, or nil
// when neither dataset is loaded or the tree cannot be parsed. Asking for a
// snapshot starts loading that dataset; the load runs this again when it lands.
func (h *Handler) datasetDiagnostics(ctx context.Context, engine *memo.Engine, fileID string) []datadiag.Diagnostic {
	tree, err := facts.ParseTree(ctx, engine, fileID)
	if err != nil || tree == nil {
		return nil
	}
	// Suppress dataset type diagnostics on an unparsable buffer: error recovery can
	// reparent nodes and compose a wrong option path, yielding spurious warnings
	// (gopls suppresses type diagnostics in unparsable files for the same reason).
	// Revisit when a repair pass exists (adoption plan #5) — then run dataset
	// diagnostics on the repaired tree and suppress only when repair failed.
	if tree.Root().HasError() {
		return nil
	}

	var out []datadiag.Diagnostic
	if optionsData := h.options.Snapshot(); optionsData != nil {
		if optionsData.ID.Exact {
			out = append(out, datadiag.OptionDiagnostics(tree, optionsData.Index)...)
		}
		out = append(out, datadiag.OptionTypeDiagnostics(tree, optionsData.Index)...)
	}
	return append(out, datadiag.PackageDiagnostics(tree, h.packages.Snapshot)...)
}

// enrichSyntaxDiagnostics appends option-schema guidance ("— <path> accepts
// options like ...") to syntax-error messages whose range sits under a binding
// path that resolves to an option group in the loaded index. Like the dataset
// diagnostics it depends on the index identity, so it runs where they are
// appended (computeFileDiagnostics) rather than in the memoized static set; the
// datadiag helper copies before changing any message, so the memoized slice is
// never mutated. With no index or an unparseable file it returns diags unchanged.
func (h *Handler) enrichSyntaxDiagnostics(ctx context.Context, engine *memo.Engine, fileID string, diags []syntax.Diagnostic) []syntax.Diagnostic {
	if len(diags) == 0 {
		return diags
	}
	data := h.options.Snapshot()
	if data == nil {
		return diags
	}
	errors, err := facts.SyntaxErrors(ctx, engine, fileID)
	if err != nil || len(errors) == 0 {
		return diags
	}
	tree, err := facts.ParseTree(ctx, engine, fileID)
	if err != nil {
		return diags
	}
	return datadiag.EnrichSyntaxDiagnostics(tree, errors, data.Index, diags)
}

// appendDataset appends the plain syntax.Diagnostic of each rich dataset
// diagnostic (dropping the per-fix suggestions, which the code-action path
// recomputes) onto dst.
func appendDataset(dst []syntax.Diagnostic, rich []datadiag.Diagnostic) []syntax.Diagnostic {
	for _, d := range rich {
		dst = append(dst, d.Diagnostic)
	}
	return dst
}

// datasetCodeActions offers, for each unknown-option / unknown-package diagnostic
// overlapping the requested range, one "Change to '<name>'" quick fix per
// suggestion whose edit replaces exactly the flagged range. It recomputes the
// rich diagnostics from the same tree and indexes the publish path used, so each
// action pairs with the exact diagnostic it fixes, mirroring danglingFollowsActions.
func (h *Handler) datasetCodeActions(ctx context.Context, fileID, uri string, requested syntax.Range) []CodeAction {
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
	var actions []CodeAction
	for _, d := range h.datasetDiagnostics(ctx, h.memo, fileID) {
		if len(d.Suggestions) == 0 || !rangesOverlap(d.Range, requested) {
			continue
		}
		start, end := tree.OffsetAt(d.Range.Start), tree.OffsetAt(d.Range.End)
		for _, text := range d.Suggestions {
			edits := []edit.Edit{{Start: start, End: end, Text: text}}
			actions = appendEditAction(ctx, actions, "Change to '"+text+"'", d.Diagnostic, tree, uri, edits)
		}
	}
	return actions
}

// refreshOpenDiagnostics recomputes and republishes diagnostics for every open
// document through the per-URI coalescer, so a republish serializes with the
// edit path and always reads the buffer as of its own run (never a snapshot
// pinned on the dataset-load goroutine, which an edit could outdate while the
// refresh sat queued). It is the re-publish hook a dataset load triggers; with
// no open documents it is a cheap no-op (the common case at initialize, before
// any didOpen). schedule never blocks, so calling from a loader goroutine is
// safe; a queue-full drop re-arms on the next edit or dataset load.
func (h *Handler) refreshOpenDiagnostics() {
	for _, file := range openFiles(h.vfs.Snapshot()) {
		h.diag.schedule(file.uri, file.path, false)
	}
}
