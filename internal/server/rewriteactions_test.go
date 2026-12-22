package server

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

func TestRewriteActions(t *testing.T) {
	const src = "{ pkgs, lib }: {\n  a = with lib; [ mkIf mkForce ];\n  b = with pkgs; [ ripgrep brandnew ];\n  c = { x.y = 1; };\n}\n"
	const (
		withLib  = "Write 'lib.' instead of 'with lib;' (refactor.rewrite)"
		withPkgs = "Write 'pkgs.' instead of 'with pkgs;' (refactor.rewrite)"
		nest     = "Write as 'x = { y = ...; };' (refactor.rewrite)"
	)
	dir := t.TempDir()
	index := filepath.Join(dir, "packages.json")
	writeFile(t, index, `{"version": 2, "packages": {
		"ripgrep": {"name": "ripgrep-14", "pname": "ripgrep", "version": "14", "meta": {}},
		"brandnew": {"name": "brandnew-1", "pname": "brandnew", "version": "1", "meta": {}}}}`)

	for _, tt := range []struct {
		name, at string
		packages bool
		only     []string
		want     []string
	}{
		{"everything", "with lib", false, nil, []string{withLib}},
		{"the kind", "with lib", false, []string{"refactor.rewrite"}, []string{withLib}},
		{"a kind above", "with lib", false, []string{"refactor"}, []string{withLib}},
		{"several kinds", "with lib", false, []string{"source.removeUnused", "refactor"}, []string{withLib}},
		{"quick fixes", "with lib", false, []string{"quickfix"}, nil},
		{"another refactoring", "with lib", false, []string{"refactor.extract"}, nil},
		{"a longer name", "with lib", false, []string{"refactor.rewrites"}, nil},
		{"names of the package data", "with pkgs", true, []string{"refactor"}, []string{withPkgs}},
		{"no package data", "with pkgs", false, []string{"refactor"}, nil},
		{"a binding", "x.y", false, []string{"refactor"}, []string{nest}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler := newTestHandler()
			defer handler.Close()
			root := t.TempDir()
			if tt.packages {
				initWithPackages(t, handler, root, index)
			} else {
				initWorkspace(t, handler, root)
			}
			uri := mustURI(t, filepath.Join(root, "a.nix"))
			openDocument(t, handler, uri, src)
			if tt.packages {
				// The data loads for the first request about a package.
				line, char := posOf(t, src, "ripgrep", 0)
				requestHover(t, handler, uri, line, char)
				settle(t, handler)
			}
			line, char := posOf(t, src, tt.at, 0)
			got := titles(requestCodeActions(t, handler, uri, line, char, line, char, tt.only))
			if !slices.Equal(got, tt.want) {
				t.Errorf("actions = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRewriteActionEdit(t *testing.T) {
	const src = "{ lib }: with lib; [ mkIf mkForce ]\n"
	handler := newTestHandler()
	defer handler.Close()
	root := t.TempDir()
	initWorkspace(t, handler, root)
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	if _, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidOpen, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri, "text": src, "version": 1},
	})); err != nil {
		t.Fatal(err)
	}
	line, char := posOf(t, src, "with", 0)
	ask := func() CodeAction {
		t.Helper()
		actions := requestCodeActions(t, handler, uri, line, char, line, char, []string{"refactor"})
		if len(actions) != 1 {
			t.Fatalf("actions = %q, want one", titles(actions))
		}
		return actions[0]
	}
	if got, want := applyEdits(t, src, editsFor(t, ask(), uri)), "{ lib }: [ lib.mkIf lib.mkForce ]\n"; got != want {
		t.Errorf("result = %q, want %q", got, want)
	}

	handler.nix.mu.Lock()
	handler.nix.versionedEdits = true
	handler.nix.mu.Unlock()
	changes := ask().Edit.DocumentChanges
	if len(changes) != 1 || changes[0].TextDocument.Version == nil || *changes[0].TextDocument.Version != 1 {
		t.Errorf("document changes = %+v, want one for version 1", changes)
	}
}
