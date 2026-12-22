package server

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
)

// TestCodesAreConstants: codes.TestAllIsComplete compares the list with the Code*
// constants, so a diagnostic whose code is written out would escape it.
func TestCodesAreConstants(t *testing.T) {
	check := func(path string, value ast.Expr) {
		if lit, ok := value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if code, err := strconv.Unquote(lit.Value); err != nil || !slices.Contains(codes.All(), code) {
				t.Errorf("%s: codes.All lacks %s", path, lit.Value)
			}
		}
	}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Code" {
					check(path, n.Value)
				}
			case *ast.CallExpr:
				if f, ok := n.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "New" && len(n.Args) > 3 {
					if x, ok := f.X.(*ast.Ident); ok && x.Name == "diag" {
						check(path, n.Args[2])
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// actionsFor asks for the quick fixes of one diagnostic, the way an editor does.
func actionsFor(t *testing.T, handler *Handler, uri string, d protocolDiagnostic) []CodeAction {
	t.Helper()
	result, err := handler.Handle(context.Background(), "textDocument/codeAction", mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri}, "range": d.Range,
		"context": map[string]any{"diagnostics": []protocolDiagnostic{d}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	actions, _ := result.([]CodeAction)
	return actions
}

func codesOf(diagnostics []protocolDiagnostic) []string {
	var out []string
	for _, d := range diagnostics {
		out = append(out, d.Code)
	}
	return out
}

// lockAt is a flake.lock whose nixpkgs is nixos-unstable of the given day.
func lockAt(t *testing.T, day string) string {
	t.Helper()
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	const source = `"type":"github","owner":"NixOS","repo":"nixpkgs"`
	return fmt.Sprintf(`{"version":7,"root":"root","nodes":{"root":{"inputs":{"nixpkgs":"nixpkgs"}},`+
		`"nixpkgs":{"original":{%s,"ref":"nixos-unstable"},"locked":{%s,"rev":"x","lastModified":%d}}}}`, source, source, at.Unix())
}

func TestRenamedOptions(t *testing.T) {
	const (
		one   = "{ config, ... }:\n{\n  hardware.opengl.enable = true;\n}\n"
		two   = "{ config, ... }:\n{\n  hardware.opengl.enable = true;\n  services.logind.killUserProcesses = true;\n}\n"
		three = "{ config, ... }:\n{\n  hardware.opengl.enable = true; # nixls: ignore\n  services.logind.killUserProcesses = true;\n}\n"
	)
	root := t.TempDir()
	lock := filepath.Join(root, "flake.lock")
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, lock, lockAt(t, "2026-06-15"))
	for name, src := range map[string]string{"one.nix": one, "two.nix": two, "three.nix": three} {
		writeFile(t, filepath.Join(root, name), src)
	}
	handler := newTestHandler()
	defer handler.Close()
	initWithDatasets(t, handler, root, optionsFixturePath(t), packagesFixturePath(t))
	oneURI, twoURI, threeURI := mustURI(t, filepath.Join(root, "one.nix")), mustURI(t, filepath.Join(root, "two.nix")), mustURI(t, filepath.Join(root, "three.nix"))

	// one.nix stays closed.
	d := waitForDiagnostics(t, handler, oneURI, 1)[0]
	if d.Code != "renamed-option" || !slices.Equal(d.Tags, []int{2}) {
		t.Fatalf("diagnostic = %+v, want renamed-option with tag 2", d)
	}

	openDocument(t, handler, twoURI, two)
	d = waitForDiagnostics(t, handler, twoURI, 2)[0]
	actions := actionsFor(t, handler, twoURI, d)
	change := actionByTitle(t, actions, "Change to 'hardware.graphics.enable'")
	if got, want := applyEdits(t, two, change.Edit.Changes[twoURI]), strings.Replace(two, "opengl", "graphics", 1); got != want {
		t.Errorf("one rename gives\n%s\nwant\n%s", got, want)
	}
	all := actionByTitle(t, actions, "Rename all renamed options")
	want := strings.NewReplacer("opengl", "graphics", "logind.killUserProcesses", "logind.settings.Login.KillUserProcesses").Replace(two)
	if got := applyEdits(t, two, all.Edit.Changes[twoURI]); got != want {
		t.Errorf("all renames give\n%s\nwant\n%s", got, want)
	}

	// An ignored option is not renamed with the rest.
	openDocument(t, handler, threeURI, three)
	d = waitForDiagnostics(t, handler, threeURI, 1)[0]
	if titles := actionTitles(actionsFor(t, handler, threeURI, d)); slices.Contains(titles, "Rename all renamed options") {
		t.Errorf("actions = %q, want no rename of the ignored option", titles)
	}

	// Without a lock file the release is unknown, for closed files too.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	handler.keeper.Touch(lock)
	waitForDiagnostics(t, handler, oneURI, 0)
	waitForDiagnostics(t, handler, twoURI, 0)
}

func TestUntrackedFile(t *testing.T) {
	const src = "{\n  patches = [ ./a.patch ./tracked.patch ./link ./dir ./gone ];\n  text = builtins.readFile ./b.txt;\n  src = ./lib.nix;\n  lib = import ./lib.nix;\n}\n"
	root := t.TempDir()
	for name, text := range map[string]string{
		"flake.nix": "{ outputs = _: { }; }", "main.nix": src, "a.patch": "", "tracked.patch": "", "b.txt": "", "lib.nix": "{ }", "dir/x": "", "other.txt": "",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, name), text)
	}
	if err := os.Symlink("a.patch", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init")
	runGit(t, root, "add", "flake.nix", "main.nix", "tracked.patch")
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	uri := mustURI(t, filepath.Join(root, "main.nix"))
	openDocument(t, handler, uri, src)

	var got []string
	for _, d := range settled(t, handler, uri) {
		if d.Code != "missing-import" {
			got = append(got, fmt.Sprintf("%d %s", d.Range.Start.Line, d.Code))
		}
	}
	slices.Sort(got)
	// `src = ./lib.nix` is a second place, so it has its own warning.
	want := []string{"1 untracked-file", "2 untracked-file", "3 untracked-file", "4 untracked-import"}
	if !slices.Equal(got, want) {
		t.Fatalf("diagnostics = %q, want %q", got, want)
	}

	d, _ := diagnosticWithCode(settled(t, handler, uri), "untracked-file")
	command := actionByTitle(t, actionsFor(t, handler, uri, d), "Run git add a.patch").Command
	execute := func(argument any) error {
		_, err := handler.Handle(context.Background(), "workspace/executeCommand", mustJSON(t, map[string]any{
			"command": command.Command, "arguments": []any{argument},
		}))
		return err
	}
	if err := execute(command.Arguments[0]); err != nil {
		t.Fatal(err)
	}
	if out, _ := gitOutput(t, root, "ls-files", "a.patch"); !strings.Contains(out, "a.patch") {
		t.Errorf("a.patch is still untracked")
	}
	if left := waitForDiagnostics(t, handler, uri, 3); left[0].Range.Start.Line == 1 {
		t.Errorf("the warning stays: %+v", left)
	}
	assertInvalidParams(t, execute(filepath.Join(root, "other.txt")))
}

func TestUntrackedFileOutsideFlake(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "main.nix"), "{ src = ./a; }")
	writeFile(t, filepath.Join(root, "a"), "")
	runGit(t, root, "init")
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	waitForDiagnostics(t, handler, mustURI(t, filepath.Join(root, "main.nix")), 0)
}

func TestIgnoreComments(t *testing.T) {
	const src = "let\n  a = 1; # nixls: ignore unused-binding\n  b = 2; # nixls: ignore unused-bindin\n  c = 3;\nin 4\n"
	root := t.TempDir()
	path := filepath.Join(root, "main.nix")
	writeFile(t, path, src)
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	uri := mustURI(t, path)

	want := []string{"unknown-ignore-code", "unused-binding", "unused-binding"}
	check := func(when string) {
		t.Helper()
		got := codesOf(settled(t, handler, uri))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: diagnostics = %q, want %q", when, got, want)
		}
	}
	check("closed")
	openDocument(t, handler, uri, src)
	check("open")

	// The unused fixes leave the ignored binding alone.
	if titles := actionTitles(requestCodeActions(t, handler, uri, 1, 2, 1, 3, nil)); slices.Contains(titles, "Remove unused 'a'") {
		t.Errorf("actions on the ignored binding = %q", titles)
	}
	actionByTitle(t, requestCodeActions(t, handler, uri, 3, 2, 3, 3, nil), "Remove unused 'c'")

	var last protocolDiagnostic
	for _, d := range settled(t, handler, uri) {
		if d.Range.Start.Line == 3 {
			last = d
		}
	}
	action := actionByTitle(t, actionsFor(t, handler, uri, last), "Ignore unused-binding here")
	fixed := applyEdits(t, src, action.Edit.Changes[uri])
	if want := strings.Replace(src, "  c = 3", "  # nixls: ignore unused-binding\n  c = 3", 1); fixed != want {
		t.Errorf("ignore fix gives\n%s\nwant\n%s", fixed, want)
	}
	openDocument(t, handler, uri, fixed)
	waitForDiagnostics(t, handler, uri, 2)

	// A diagnostic the client made up gets no comment.
	last.Code = "made-up"
	if titles := actionTitles(actionsFor(t, handler, uri, last)); slices.Contains(titles, "Ignore made-up here") {
		t.Errorf("actions = %q", titles)
	}
}
