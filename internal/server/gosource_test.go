package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gosource"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

const goBuildFile = `{ lib, buildGoModule, workspaceRoot }:
buildGoModule {
  pname = "x";
  src = lib.fileset.toSource {
    root = workspaceRoot;
    fileset = lib.fileset.unions [
      (workspaceRoot + "/go.mod")
      (workspaceRoot + "/tools/x")
    ];
  };
  subPackages = [ "tools/x" ];
}
`

// goWorkspace writes a module whose command imports a package that the source leaves
// out, and returns its directory and the path of the Nix file.
func goWorkspace(t *testing.T) (root, path string) {
	t.Helper()
	root = t.TempDir()
	path = filepath.Join(root, "tools", "x", "package.nix")
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }\n")
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/m\n")
	writeFile(t, filepath.Join(root, "go-packages", "outbound", "o.go"), "package outbound\n")
	writeFile(t, filepath.Join(root, "tools", "x", "main.go"), importsOutbound)
	writeFile(t, path, goBuildFile)
	return root, path
}

const (
	importsOutbound = "package main\n\nimport _ \"example.com/m/go-packages/outbound\"\n"
	importsNothing  = "package main\n"
)

func wantMissing(t *testing.T, h *Handler, uri string, want bool) {
	t.Helper()
	got := codesOf(settled(t, h, uri))
	if found := slices.Contains(got, gosource.CodeSourceMissingPackage); found != want || !want && len(got) > 0 {
		t.Helper()
		t.Fatalf("shows %v, want the warning: %v", got, want)
	}
}

func TestSourceMissingPackage(t *testing.T) {
	root, path := goWorkspace(t)
	h := newTestHandler()
	defer h.Close()
	initWorkspace(t, h, root)
	uri := mustURI(t, path)
	wantMissing(t, h, uri, true) // while it is closed
	openDocument(t, h, uri, goBuildFile)
	d := waitForDiagnostics(t, h, uri, 1)[0]
	const message = "the source leaves out go-packages/outbound, which tools/x imports; the build will not find it"
	if d.Message != message || d.Range.Start.Line != 5 {
		t.Errorf("shows %+v", d)
	}

	actions := actionsFor(t, h, uri, d)
	fix := actionByTitle(t, actions, "Add go-packages/outbound to the source")
	fixed := applyEdits(t, goBuildFile, editsFor(t, fix, uri))
	const entry = "      (workspaceRoot + \"/tools/x\")\n"
	if want := strings.Replace(goBuildFile, entry, entry+"      (workspaceRoot + \"/go-packages/outbound\")\n", 1); fixed != want {
		t.Errorf("the fix gives\n%s", fixed)
	}
	silent := applyEdits(t, goBuildFile, editsFor(t, actionByTitle(t, actions, "Ignore source-missing-package here"), uri))
	for name, text := range map[string]string{
		"the fix":               fixed,
		"the comment":           silent,
		"a comment for all":     strings.Replace(goBuildFile, "unions [", "unions [ # nixls: ignore", 1),
		"a comment on the file": "# nixls: ignore-file source-missing-package\n" + goBuildFile,
	} {
		t.Run(name, func(t *testing.T) {
			changeDocument(t, h, uri, text)
			wantMissing(t, h, uri, false)
			changeDocument(t, h, uri, goBuildFile)
			wantMissing(t, h, uri, true)
		})
	}
}

func changeDocument(t *testing.T, h *Handler, uri, text string) {
	t.Helper()
	if _, err := h.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
		"textDocument":   map[string]any{"uri": uri},
		"contentChanges": []map[string]any{{"text": text}},
	})); err != nil {
		t.Fatal(err)
	}
}

// TestSourceFollowsGoFiles changes only Go files, which no Nix file shows.
func TestSourceFollowsGoFiles(t *testing.T) {
	for _, open := range []bool{false, true} {
		root, path := goWorkspace(t)
		h := newTestHandler()
		defer h.Close()
		initWorkspace(t, h, root)
		uri, main, mod := mustURI(t, path), filepath.Join(root, "tools", "x", "main.go"), filepath.Join(root, "go.mod")
		if open {
			openDocument(t, h, uri, goBuildFile)
		}
		wantMissing(t, h, uri, true)
		change := func(path, content string) {
			writeFile(t, path, content)
			sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, path), "type": 2}})
		}
		change(main, importsNothing)
		wantMissing(t, h, uri, false)
		change(main, importsOutbound)
		wantMissing(t, h, uri, true)
		change(mod, "module example.com/another\n")
		wantMissing(t, h, uri, false)
		change(mod, "module example.com/m\n")
		wantMissing(t, h, uri, true)

		// A client that does not watch Go files still says when it saves.
		writeFile(t, main, importsNothing)
		if _, err := h.Handle(context.Background(), lsp.MethodTextDocumentDidSave, mustJSON(t, map[string]any{
			"textDocument": map[string]any{"uri": uri},
		})); err != nil {
			t.Fatal(err)
		}
		wantMissing(t, h, uri, false)
	}
}

// TestSourceIsNotKept changes Go files between two starts of the server.
func TestSourceIsNotKept(t *testing.T) {
	root, path := goWorkspace(t)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	dir, uri := t.TempDir(), mustURI(t, path)
	settings := map[string]any{"optionsPath": "off", "packagesPath": "off"}
	for i, source := range []string{importsNothing, importsOutbound, importsNothing, importsOutbound} {
		writeFile(t, filepath.Join(root, "tools", "x", "main.go"), source)
		found, _ := firstPass(t, dir, root, settings)
		if got, want := len(found[uri]) == 1, source == importsOutbound; got != want {
			t.Errorf("start %d shows %+v, want the warning: %v", i, found[uri], want)
		}
	}
}

func TestSourceLeavesOutIgnoredDirectory(t *testing.T) {
	root, path := goWorkspace(t)
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	h := newTestHandler()
	defer h.Close()
	initWorkspace(t, h, root)
	wantMissing(t, h, mustURI(t, path), true)

	writeFile(t, filepath.Join(root, ".gitignore"), "/go-packages/\n")
	runGit(t, root, "rm", "-rq", "--cached", "go-packages")
	other := newTestHandler()
	defer other.Close()
	initWorkspace(t, other, root)
	wantMissing(t, other, mustURI(t, path), false)
}
