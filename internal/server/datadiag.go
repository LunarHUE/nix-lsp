package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// releasesOf returns the releases that the workspace's flake.lock names. They are
// unknown when it is missing or unreadable.
func releasesOf(state *project.State) renamed.Releases {
	return renamed.ReleasesOf(readLock(state.Lock))
}

// datasetDiagnostics returns the unknown-option, option-type, renamed-option and
// unknown-package diagnostics of tree. It asks for the packages only if tree names one.
//
// Error recovery can reparent nodes and make a wrong option path, so a broken tree
// gets none.
func datasetDiagnostics(tree *syntax.Tree, data *dataset.Snapshot[*options.Index], at renamed.Releases, loadPackages func() *dataset.Snapshot[*packages.Index]) []datadiag.Diagnostic {
	if tree.Root().HasError() {
		return nil
	}
	var found []datadiag.Diagnostic
	if data != nil && data.ID.Exact {
		found = datadiag.OptionDiagnostics(tree, data.Index)
		found = append(found, datadiag.OptionTypeDiagnostics(tree, data.Index)...)
		found = append(found, datadiag.RenamedOptions(tree, data.Index, at)...)
	}
	return append(found, datadiag.PackageDiagnostics(tree, loadPackages)...)
}

// check runs the checks that need nixpkgs data on doc, with the data of its flake.
func (h *Handler) check(ctx context.Context, doc *document) (*checked, error) {
	nixpkgs := doc.snap.flakeOf(doc.path)
	load := func() *dataset.Snapshot[*packages.Index] { return h.packagesFor(nixpkgs) }
	return doc.snap.Open[doc.path].check(ctx, doc.path, doc.file, h.optionsFor(nixpkgs), nixpkgs.Releases, doc.snap.Own, doc.snap.Disk, load)
}

// datasetCodeActions offers one "Change to '<name>'" quick fix for each
// suggestion of a dataset diagnostic that overlaps the requested range. On one of
// several renamed options it also offers to rename them all.
func (h *Handler) datasetCodeActions(ctx context.Context, doc *document, requested syntax.Range) []CodeAction {
	checks, err := h.check(ctx, doc)
	if err != nil {
		return nil // ctx is done
	}
	var actions []CodeAction
	renames := false
	for _, d := range checks.data {
		if !rangesOverlap(d.Range, requested) {
			continue
		}
		renames = renames || d.Code == datadiag.CodeRenamedOption && len(d.Suggestions) > 0
		start, end := doc.tree.OffsetAt(d.Range.Start), doc.tree.OffsetAt(d.Range.End)
		for _, text := range d.Suggestions {
			edits := []edit.Edit{{Start: start, End: end, Text: text}}
			actions = appendEditAction(ctx, actions, "Change to '"+text+"'", d.Diagnostic, doc.tree, doc.uri, edits)
		}
	}
	if renames {
		actions = append(actions, renameAllOptions(ctx, doc, checks.options.Index, checks.releases)...)
	}
	return actions
}

// renameAllOptions returns the action that renames every renamed option of the
// file, if there are several. It leaves out those that a comment ignores.
func renameAllOptions(ctx context.Context, doc *document, index *options.Index, at renamed.Releases) []CodeAction {
	rules := ignore.Parse(doc.tree)
	var edits []edit.Edit
	for _, e := range datadiag.RenamedOptionEdits(doc.tree, index, at) {
		if !rules.Silences(syntax.Diagnostic{Code: datadiag.CodeRenamedOption, Range: e.Range}) {
			edits = append(edits, edit.Edit{Start: doc.tree.OffsetAt(e.Range.Start), End: doc.tree.OffsetAt(e.Range.End), Text: string(e.NewText)})
		}
	}
	if len(edits) < 2 {
		return nil
	}
	actions := appendEditAction(ctx, nil, "Rename all renamed options", syntax.Diagnostic{}, doc.tree, doc.uri, edits)
	for i := range actions {
		actions[i].Diagnostics = nil
	}
	return actions
}
