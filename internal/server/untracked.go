package server

import (
	"context"
	"fmt"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// untrackedFileDiagnostics warns about the files in read that the flake cannot see
// because git does not track them. imported holds the imports of the file, whose
// own warning is enough for a path that is in both.
func untrackedFileDiagnostics(state *project.State, tree *syntax.Tree, imported, read []imports.Import) []syntax.Diagnostic {
	var findings []diag.Finding
	for _, target := range read {
		if !static.ShouldWarnUntrackedFile(state, target) || slices.ContainsFunc(imported, func(other imports.Import) bool {
			return other.Range == target.Range && static.ShouldWarnUntracked(state, other)
		}) {
			continue
		}
		findings = append(findings, diag.New(target.Range, syntax.SeverityWarning, mistakes.CodeUntrackedFile,
			fmt.Sprintf("file %s exists but is not git-tracked; Nix flakes only see git-tracked files, so run git add", target.Literal)))
	}
	var diagnostics []syntax.Diagnostic
	for _, p := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings) {
		diagnostics = append(diagnostics, p.Diagnostic)
	}
	return diagnostics
}

// gitAddActions offers to track each untracked file that has a warning in the
// requested range.
func (h *Handler) gitAddActions(ctx context.Context, doc *document, requested syntax.Range) ([]CodeAction, error) {
	refs, err := doc.file.Refs(ctx)
	if err != nil {
		return nil, err
	}
	outside := func(ref imports.Ref) bool { return !rangesOverlap(ref.Range, requested) }
	imported := h.keeper.Resolve(doc.path, slices.DeleteFunc(slices.Clone(refs), outside))
	read := h.keeper.Resolve(doc.path, slices.DeleteFunc(mistakes.FileRefsNear(doc.tree, doc.tree.OffsetAt(requested.Start), doc.tree.OffsetAt(requested.End)), outside))
	var actions []CodeAction
	for _, target := range imported {
		if static.ShouldWarnUntracked(doc.state, target) {
			actions = append(actions, gitAddCodeAction(doc, target, static.ImportDiagnostics(doc.state, doc.tree, []imports.Import{target})))
		}
	}
	for _, target := range read {
		if found := untrackedFileDiagnostics(doc.state, doc.tree, imported, []imports.Import{target}); len(found) > 0 {
			actions = append(actions, gitAddCodeAction(doc, target, found))
		}
	}
	return actions, nil
}
