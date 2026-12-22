package server

import (
	"context"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fixes"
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
func (h *Handler) fixActions(ctx context.Context, uri string, requested syntax.Range) []CodeAction {
	fileID, file, tree := h.parsedNix(ctx, uri)
	if tree == nil {
		return nil
	}
	diagnostics, err := facts.FileDiagnostics(ctx, h.memo, fileID)
	if err != nil {
		return nil
	}
	found := fixes.Unused(file, tree, requested)
	names := packageNames{index: sync.OnceValue(func() *packages.Index {
		if data := h.packages.Snapshot(); data != nil {
			return data.Index
		}
		return nil
	})}
	found = append(found, fixes.Undefined(file, tree, requested, names)...)

	var actions []CodeAction
	add := func(fix fixes.Fix, diagnostic *syntax.Diagnostic) {
		before := len(actions)
		var diag syntax.Diagnostic
		if diagnostic != nil {
			diag = *diagnostic
		}
		actions = appendEditAction(ctx, actions, fix.Title, diag, tree, uri, fix.Edits)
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

// sourceActions returns the actions on the whole file, for an editor that asks
// only for those.
func (h *Handler) sourceActions(ctx context.Context, params codeActionParams) any {
	wanted := false
	for _, kind := range params.Context.Only {
		wanted = wanted || kind == kindRemoveUnused || strings.HasPrefix(kindRemoveUnused, kind+".")
	}
	if !wanted {
		return nil
	}
	uri := params.TextDocument.URI
	_, file, tree := h.parsedNix(ctx, uri)
	fix, ok := fixes.AllUnused(file, tree)
	if !ok || len(fix.Edits) == 0 {
		return nil
	}
	actions := appendEditAction(ctx, nil, fix.Title, syntax.Diagnostic{}, tree, uri, fix.Edits)
	if len(actions) == 0 {
		return nil
	}
	actions[0].Kind, actions[0].Diagnostics = kindRemoveUnused, nil
	return actions
}

// parsedNix returns the scopes and the tree of a .nix file. The tree is nil when
// there is none.
func (h *Handler) parsedNix(ctx context.Context, uri string) (string, *scopes.File, *syntax.Tree) {
	fileID, ok := h.optionFileInputForURI(uri)
	if !ok {
		return "", nil, nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return "", nil, nil
	}
	file, err := facts.Scopes(ctx, h.memo, fileID)
	if err != nil || file == nil {
		return "", nil, nil
	}
	return fileID, file, tree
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
