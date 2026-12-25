package server

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gotests"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// gotests.go answers for the names of Go tests in strings. The files on disk count, since
// Nix does not see what an editor has not saved.

// goTests keeps which tests all sessions found.
var goTests = gotests.NewCache()

// goTestsAt returns the tests whose name is at pos.
func (h *Handler) goTestsAt(ctx context.Context, doc *document, names *scopes.File, pos syntax.Position) (gotests.Mention, []gotests.Place, error) {
	name, ok := gotests.NameAt(doc.tree, pos)
	if !ok {
		return name, nil, nil
	}
	places, err := gotests.Find(ctx, doc.tree, names, doc.path, doc.state, goTests, name)
	return name, places, err
}

// maxShownTests is how many tests of the same name a hover shows.
const maxShownTests = 3

func (h *Handler) goTestHover(ctx context.Context, doc *document, names *scopes.File, pos syntax.Position) *Hover {
	name, places, err := h.goTestsAt(ctx, doc, names, pos)
	if err != nil || len(places) == 0 {
		return nil
	}
	var parts []string
	for i, place := range places {
		if i == maxShownTests {
			parts = append(parts, fmt.Sprintf("%d more packages have a test with this name.", len(places)-i))
			break
		}
		rel, ok := doc.state.Rel(place.Path)
		if !ok {
			continue
		}
		parts = append(parts, fence("go", place.Text)+"\n\n"+fileLink(rel, address(doc.snap, place.Path).URI, place.Range.Start.Line))
	}
	return wrapValueHover(strings.Join(parts, "\n\n"), name.Range)
}

func (h *Handler) goTestDefinitions(ctx context.Context, doc *document, pos syntax.Position) (found []Location, err error) {
	if !doc.isNix() {
		return nil, nil
	}
	names, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	_, places, err := h.goTestsAt(ctx, doc, names, pos)
	for _, place := range places {
		found = append(found, Location{URI: address(doc.snap, place.Path).URI, Range: toProtocolRange(place.Range)})
	}
	return found, err
}

// goTestActions offers the test that an unknown name can be a slip of. An editor asks for
// actions each time the cursor moves, so this looks at files only for a shown diagnostic.
func goTestActions(ctx context.Context, doc *document, names *scopes.File, shown []protocolDiagnostic, requested syntax.Range) []CodeAction {
	if !slices.ContainsFunc(shown, func(d protocolDiagnostic) bool { return d.Code == gotests.CodeUnknownGoTest }) {
		return nil
	}
	result, err := gotests.Check(ctx, doc.tree, names, doc.path, doc.state, goTests)
	if err != nil {
		return nil // ctx is done
	}
	return changeActions(ctx, doc, result.Findings, requested)
}

// goTestsChanged checks the files again whose diagnostics depend on Go tests.
func (h *Handler) goTestsChanged() {
	h.session.Update(func(next *Snapshot) []string {
		next.GoTests++
		return nil
	})
}
