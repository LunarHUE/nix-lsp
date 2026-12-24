package server

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// lockUses returns what the Keeper needs to know about hashes.
func lockUses(hashes []fetchers.LockedHash) []project.LockUse {
	uses := make([]project.LockUse, len(hashes))
	for i, h := range hashes {
		uses[i] = project.LockUse{Attr: h.Attr, Src: h.Src, Sub: h.Sub}
	}
	return uses
}

// outdatedHashDiagnostics warns about the hashes that are still those of the last commit
// although their lock file is not. found is the Keeper's answer for lockUses(hashes).
func outdatedHashDiagnostics(tree *syntax.Tree, hashes []fetchers.LockedHash, found []project.LockChange) []syntax.Diagnostic {
	var findings []diag.Finding
	for i, change := range found {
		if h := hashes[i]; change.File != "" && strings.Contains(change.Nix, h.Text()) {
			findings = append(findings, diag.New(h.Range, syntax.SeverityWarning, fetchers.CodeOutdatedHash,
				fmt.Sprintf("%s changed since the last commit but %s did not; the build will likely fail with a hash mismatch", change.File, h.Attr)))
		}
	}
	var diagnostics []syntax.Diagnostic
	for _, p := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings) {
		diagnostics = append(diagnostics, p.Diagnostic)
	}
	return diagnostics
}

// outdatedAt returns the warning about the hash at r, if doc shows one.
func (h *Handler) outdatedAt(ctx context.Context, doc *document, r syntax.Range) []protocolDiagnostic {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil
	}
	hashes := fetchers.LockedHashes(doc.tree, names)
	found := outdatedHashDiagnostics(doc.tree, hashes, h.keeper.LockChanges(doc.path, lockUses(hashes)))
	found = slices.DeleteFunc(found, func(d syntax.Diagnostic) bool { return d.Range != r })
	// An action whose diagnostics are all silenced goes away, but this one helps anyway.
	return toProtocolDiagnostics(ignore.Parse(doc.tree).Filter(found))
}
