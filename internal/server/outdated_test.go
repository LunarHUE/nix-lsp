package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

const (
	lockedPackage = "{ buildGoModule }:\nbuildGoModule {\n  pname = \"app\";\n  src = ./.;\n  vendorHash = \"" + oldHash + "\";\n}\n"
	modBefore     = "module app\n\ngo 1.25.0\n\nrequire example.org/a v1.0.0\n"
	modAfter      = "module app\n\ngo 1.25.0\n\nrequire example.org/a v1.1.0\n"
	outdatedText  = "go.mod changed since the last commit but vendorHash did not; the build will likely fail with a hash mismatch"
)

// lockRepo commits a flake with a package in app, and returns its root.
func lockRepo(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "app/package.nix"), source)
	writeFile(t, filepath.Join(root, "app/go.mod"), modBefore)
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-q", "-m", "one")
	return root
}

func startLocks(t *testing.T, root string) (*Handler, string) {
	t.Helper()
	h := newTestHandler()
	t.Cleanup(h.Close)
	initWorkspace(t, h, root)
	return h, mustURI(t, filepath.Join(root, "app/package.nix"))
}

func outdatedAt(t *testing.T, h *Handler, uri string) []protocolDiagnostic {
	t.Helper()
	var found []protocolDiagnostic
	for _, d := range settled(t, h, uri) {
		if d.Code == fetchers.CodeOutdatedHash {
			found = append(found, d)
		}
	}
	return found
}

func lockEvent(t *testing.T, h *Handler, path string) {
	t.Helper()
	if _, err := h.Handle(t.Context(), lsp.MethodWorkspaceDidChangeWatchedFiles, mustJSON(t, map[string]any{
		"changes": []map[string]any{{"uri": mustURI(t, path), "type": 2}},
	})); err != nil {
		t.Fatal(err)
	}
}

func editText(t *testing.T, h *Handler, uri, text string) {
	t.Helper()
	if _, err := h.Handle(t.Context(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri, "version": 2}, "contentChanges": []any{map[string]any{"text": text}},
	})); err != nil {
		t.Fatal(err)
	}
}

func TestOutdatedHash(t *testing.T) {
	root := lockRepo(t, lockedPackage)
	lock := filepath.Join(root, "app/go.mod")
	h, uri := startLocks(t, root)
	expect := func(step string, want int) []protocolDiagnostic {
		t.Helper()
		found := outdatedAt(t, h, uri)
		if len(found) != want {
			t.Fatalf("%s: shows %+v, want %d", step, found, want)
		}
		return found
	}
	expect("start", 0)
	writeFile(t, lock, modAfter)
	lockEvent(t, h, lock)
	d := expect("a closed file", 1)[0]
	line, character := posOf(t, lockedPackage, "\"sha256-", 0)
	if d.Message != outdatedText || d.Severity != 2 || d.Range.Start != (protocolPosition{line, character}) || d.Range.End.Line != line {
		t.Errorf("shows %+v", d)
	}

	// From here on the text of the editor counts.
	openDocument(t, h, uri, lockedPackage)
	expect("open", 1)
	editText(t, h, uri, strings.Replace(lockedPackage, oldHash, newHash, 1))
	expect("another hash", 0)
	editText(t, h, uri, strings.Replace(lockedPackage, `"`+oldHash+`"`, "null", 1))
	expect("no hash", 0)
	editText(t, h, uri, "# moved\n"+lockedPackage)
	if d := expect("moved", 1)[0]; d.Range.Start.Line != line+1 {
		t.Errorf("shows %+v", d)
	}
	editText(t, h, uri, "# moved\n"+strings.ReplaceAll(lockedPackage, "\n", "\r\n"))
	expect("CRLF", 1)
	editText(t, h, uri, strings.Replace(lockedPackage, "./.", "fetchurl { }", 1))
	expect("fetched", 0)
	editText(t, h, uri, strings.Replace(lockedPackage, "  vendorHash", "  # nixls: ignore outdated-hash\n  vendorHash", 1))
	for _, d := range settled(t, h, uri) {
		t.Errorf("an ignore comment leaves %+v", d)
	}
	editText(t, h, uri, lockedPackage)
	expect("back", 1)

	runGit(t, root, "commit", "-qam", "two")
	lockEvent(t, h, filepath.Join(root, ".git/index"))
	expect("committed", 0)
}

func TestOutdatedHashWithoutEvents(t *testing.T) {
	root := lockRepo(t, lockedPackage)
	h, uri := startLocks(t, root)
	outdatedAt(t, h, uri)
	writeFile(t, filepath.Join(root, "app/go.mod"), modAfter)
	eventually(t, "the warning", func() bool { return len(outdatedAt(t, h, uri)) == 1 })
}

func TestOutdatedHashCommittedTogether(t *testing.T) {
	root := lockRepo(t, lockedPackage)
	writeFile(t, filepath.Join(root, "app/go.mod"), modAfter)
	writeFile(t, filepath.Join(root, "app/package.nix"), strings.Replace(lockedPackage, oldHash, newHash, 1))
	h, uri := startLocks(t, root)
	if found := outdatedAt(t, h, uri); len(found) != 0 {
		t.Errorf("both changed: shows %+v", found)
	}
}

// TestOutdatedHashAfterRestart checks that the results kept for the next start hide no
// warning and bring none back.
func TestOutdatedHashAfterRestart(t *testing.T) {
	root, dir := lockRepo(t, lockedPackage), t.TempDir()
	for _, path := range []string{"app/package.nix", "app/go.mod", "flake.nix"} {
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(root, path), old, old); err != nil {
			t.Fatal(err)
		}
	}
	uri := mustURI(t, filepath.Join(root, "app/package.nix"))
	expect := func(step string, want int) {
		t.Helper()
		shown, _ := firstPass(t, dir, root, map[string]any{"optionsPath": "off", "packagesPath": "off"})
		if got := len(shown[uri]); got != want {
			t.Fatalf("%s: shows %+v, want %d", step, shown[uri], want)
		}
	}
	expect("first", 0)
	expect("second", 0)
	writeFile(t, filepath.Join(root, "app/go.mod"), modAfter)
	expect("changed", 1)
	expect("still changed", 1)
	runGit(t, root, "commit", "-qam", "two")
	expect("committed", 0)
}

func TestOutdatedHashQuickFix(t *testing.T) {
	c, _ := startBuild(t, evalOn)
	runGit(t, c.root, "init", "-q")
	writeFile(t, filepath.Join(c.root, "go.mod"), modBefore)
	runGit(t, c.root, "add", ".")
	runGit(t, c.root, "commit", "-q", "-m", "one")
	eventually(t, "the offer", func() bool { return len(c.hashActions()) == 1 })
	if d := c.hashActions()[0].Diagnostics; len(d) != 0 {
		t.Errorf("the fix belongs to %+v before the change", d)
	}
	writeFile(t, filepath.Join(c.root, "go.mod"), modAfter)
	eventually(t, "the warning on the fix", func() bool {
		actions := c.hashActions()
		return len(actions) == 1 && len(actions[0].Diagnostics) == 1 && actions[0].Diagnostics[0].Code == fetchers.CodeOutdatedHash
	})
	// The offer stays where a comment hides the warning.
	ignored := strings.Replace(goPackage, "  vendorHash", "  /* nixls: ignore */ vendorHash", 1)
	editText(t, c.handler, c.uri("package.nix"), ignored)
	line, character := posOf(t, ignored, "sha256-", 0)
	for _, a := range requestCodeActions(t, c.handler, c.uri("package.nix"), line, character, line, character, nil) {
		if a.Title == goTitle && len(a.Diagnostics) == 0 {
			return
		}
	}
	t.Error("an ignore comment takes the fix away")
}
