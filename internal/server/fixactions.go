package server

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fixes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// kindRemoveUnused is not below source.fixAll, so that an editor that fixes all on
// save does not delete code unless the user asks for this kind.
const kindRemoveUnused = "source.removeUnused"

// fixActions returns the quick fixes for unused, duplicate, empty and undefined
// names in the requested range.
func (h *Handler) fixActions(ctx context.Context, doc *document, file *scopes.File, requested syntax.Range) []CodeAction {
	tree := doc.tree
	found := fixes.Unused(file, tree, requested)
	names := packageNames{index: sync.OnceValue(func() *packages.Index {
		if data := h.packagesFor(doc.snap.flakeOf(doc.path)); data != nil {
			return data.Index
		}
		return nil
	})}
	found = append(found, fixes.Undefined(file, tree, requested, names)...)
	// An editor asks each time the cursor moves, and the diagnostics take a pass over
	// the file.
	if len(found) == 0 && !slices.ContainsFunc(file.Bindings, func(b *scopes.Binding) bool {
		return b.Unused() && static.ReportsUnused(b) && rangesOverlap(b.NameRange, requested)
	}) {
		return nil
	}
	diagnostics := ignore.Parse(tree).Filter(static.BindingDiagnostics(file, tree))

	var actions []CodeAction
	add := func(fix fixes.Fix, diagnostic *syntax.Diagnostic) {
		before := len(actions)
		var diag syntax.Diagnostic
		if diagnostic != nil {
			diag = *diagnostic
		}
		actions = appendEditAction(ctx, actions, fix.Title, diag, tree, doc.uri, fix.Edits)
		if diagnostic == nil && len(actions) > before {
			actions[before].Diagnostics = nil
		}
	}
	for _, fix := range found {
		if fix.Code == "" {
			add(fix, nil)
		} else if diag, ok := matchDiagnostic(diagnostics, fix.Code, fix.Range); ok {
			add(fix, &diag)
		}
	}

	unused, here := 0, false
	for _, d := range diagnostics {
		if d.Code == static.CodeUnusedBinding {
			unused++
			here = here || rangesOverlap(d.Range, requested)
		}
	}
	if here && unused > 1 {
		if fix, ok := fixes.AllUnused(file, tree); ok {
			add(fix, nil)
		}
	}
	return actions
}

// removeUnusedRequested reports whether an editor that asks only for some kinds
// asks for kindRemoveUnused.
func removeUnusedRequested(only []string) bool {
	return slices.ContainsFunc(only, func(kind string) bool {
		return kind == kindRemoveUnused || strings.HasPrefix(kindRemoveUnused, kind+".")
	})
}

// sourceActions returns the actions on the whole file, which is kindRemoveUnused.
func sourceActions(ctx context.Context, doc *document) ([]CodeAction, error) {
	if !doc.isNix() {
		return nil, nil
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	fix, ok := fixes.AllUnused(file, doc.tree)
	if !ok || len(fix.Edits) == 0 {
		return nil, nil
	}
	actions := appendEditAction(ctx, nil, fix.Title, syntax.Diagnostic{}, doc.tree, doc.uri, fix.Edits)
	for i := range actions {
		actions[i].Kind, actions[i].Diagnostics = kindRemoveUnused, nil
	}
	return actions, ctx.Err()
}

// packageNames answers from the built-in list of names, and from the downloaded
// data once it is there. Only an undefined name makes it load that data.
type packageNames struct {
	index func() *packages.Index
}

func (p packageNames) Known(name string) bool {
	if packages.Known(name) {
		return true
	}
	_, ok := p.index().Lookup([]string{name})
	return ok
}

func (p packageNames) Commands(name string) []string { return p.index().Commands(name) }
