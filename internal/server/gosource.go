package server

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gosource"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// goFiles keeps what all sessions read of Go files.
var goFiles = &gosource.Cache{Disk: gosource.OS{}}

// missingPackages returns the Go packages that the sources in file, which is at path,
// leave out. state may be nil. The answer depends on Go files, so nothing may keep it
// that does not hear of their changes.
func missingPackages(ctx context.Context, state *project.State, file *facts.File, path string) ([]mistakes.Finding, error) {
	if state == nil || !gosource.Applies(file.Content()) {
		return nil, nil
	}
	tree, err := file.Tree(ctx)
	if err != nil {
		return nil, err
	}
	names, err := file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	return gosource.Check(ctx, tree, names, path, gosource.Project{Root: state.Root, Ignored: state.Ignores}, goFiles)
}

// missingPackageActions returns the quick fixes for the left out packages in the
// requested range. An editor asks for actions each time the cursor moves, so without
// such a diagnostic among the shown ones it does not look at any Go file.
func missingPackageActions(ctx context.Context, doc *document, shown []protocolDiagnostic, requested syntax.Range) []CodeAction {
	if !slices.ContainsFunc(shown, func(d protocolDiagnostic) bool { return d.Code == gosource.CodeSourceMissingPackage }) {
		return nil
	}
	found, err := missingPackages(ctx, doc.state, doc.file, doc.path)
	if err != nil {
		return nil // ctx is done
	}
	return findingActions(ctx, doc, found, requested)
}

// isGoInput reports whether a change of the file called name can change what a Go build
// needs.
func isGoInput(name string) bool {
	return name == "go.mod" || filepath.Ext(name) == ".go" && !strings.HasSuffix(name, "_test.go")
}

// goFilesChanged checks the files again whose diagnostics depend on Go files.
func (h *Handler) goFilesChanged() {
	h.session.Update(func(next *Snapshot) []string {
		next.GoFiles++
		return nil
	})
}
