package server

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func titles(actions []CodeAction) []string {
	var titles []string
	for _, action := range actions {
		titles = append(titles, action.Title+" ("+action.Kind+")")
	}
	return titles
}

func TestCodeActionFixes(t *testing.T) {
	const unused = "let\n  a = 1; # one\n  b = 2;\n  c = 3;\nin\nc\n"
	dir := t.TempDir()
	index := filepath.Join(dir, "packages.json")
	writeFile(t, index, `{"version": 2, "packages": {
		"ripgrep": {"name": "ripgrep-14", "pname": "ripgrep", "version": "14", "meta": {"mainProgram": "rg"}},
		"brandnew": {"name": "brandnew-1", "pname": "brandnew", "version": "1", "meta": {}}}}`)
	handler := NewHandler()
	defer handler.Close()
	initWithPackages(t, handler, dir, index)

	for _, test := range []struct {
		name, source string
		line, char   int
		only         []string
		want         []string
		apply        int
		result       string
	}{
		{"one unused binding", unused, 1, 2, nil,
			[]string{"Remove unused 'a' (quickfix)", "Remove all unused bindings (quickfix)"}, 0, "let\n  b = 2;\n  c = 3;\nin\nc\n"},
		{"all from one of them", unused, 1, 2, []string{"quickfix"},
			[]string{"Remove unused 'a' (quickfix)", "Remove all unused bindings (quickfix)"}, 1, "let\n  c = 3;\nin\nc\n"},
		{"all as a source action", unused, 5, 0, []string{"source"},
			[]string{"Remove all unused bindings (source.removeUnused)"}, 0, "let\n  c = 3;\nin\nc\n"},
		{"all on save", unused, 5, 0, []string{"source.removeUnused"},
			[]string{"Remove all unused bindings (source.removeUnused)"}, 0, "let\n  c = 3;\nin\nc\n"},
		{"not in the general fix on save", unused, 1, 2, []string{"source.fixAll"}, nil, 0, ""},
		{"no refactoring", unused, 1, 2, []string{"refactor"}, nil, 0, ""},
		{"elsewhere", unused, 5, 0, nil, nil, 0, ""},
		{"the only unused binding", "let a = 1; c = 3; in c", 0, 4, nil, []string{"Remove unused 'a' (quickfix)"}, 0, "let c = 3; in c"},
		{"nothing unused", "let c = 3; in c", 0, 4, []string{"source"}, nil, 0, ""},
		{"a syntax error", "let a = 1; b = ; in b", 0, 4, []string{"source"}, nil, 0, ""},
		{"missing argument", "{ lib }: lib.x hello", 0, 16, nil, []string{"Add argument 'hello' (quickfix)"}, 0, "{ lib, hello }: lib.x hello"},
		{"a package only the data has", "{ lib }: lib.x brandnew", 0, 16, nil, []string{"Add argument 'brandnew' (quickfix)"}, 0, "{ lib, brandnew }: lib.x brandnew"},
		{"a command", "{ pkgs }: rg", 0, 10, nil, []string{"Use 'pkgs.ripgrep' (quickfix)"}, 0, "{ pkgs }: pkgs.ripgrep"},
	} {
		t.Run(test.name, func(t *testing.T) {
			uri := mustURI(t, filepath.Join(dir, "a.nix"))
			openDocument(t, handler, uri, test.source)
			actions := requestCodeActions(t, handler, uri, test.line, test.char, test.line, test.char, test.only)
			got := titles(actions)
			if test.name == "a command" && len(got) > 1 {
				got = got[:1] // the others are in the tests of the fixes package
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", titles(actions), test.want)
			}
			if test.want == nil {
				return
			}
			action := actions[test.apply]
			result := applyEdits(t, test.source, editsFor(t, action, uri))
			if result != test.result {
				t.Errorf("result = %q, want %q", result, test.result)
			}
			if tree, err := syntax.Parse([]byte(result)); err != nil || tree.Root().HasError() {
				t.Errorf("%q does not parse", result)
			}
			if single := action.Title == "Remove unused 'a'"; single != (len(action.Diagnostics) == 1) {
				t.Errorf("diagnostics of %q = %+v", action.Title, action.Diagnostics)
			}
		})
	}
}
