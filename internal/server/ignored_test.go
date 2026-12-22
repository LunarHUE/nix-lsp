package server

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// A file in a directory that git ignores is a single file: nothing lists it, and
// everything works while it is open.
func TestFilesInIgnoredDirectories(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init")
	a, inside, other := filepath.Join(root, "a.nix"), filepath.Join(root, "out", "in.nix"), filepath.Join(root, "out", "other.nix")
	const aText, insideText = "(import ./out/other.nix).hidden", "let used = import ./other.nix; unused = 1; in [ used.hidden (import ../a.nix) (import ./gone.nix) us ]"
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, ".gitignore"), "/out/\n")
	writeFile(t, a, aText)
	runGit(t, root, "add", ".")
	writeFile(t, inside, insideText)
	writeFile(t, other, "{ hidden = 1; }")

	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 64)}
	handler.SetNotifier(notifier)
	initWorkspace(t, handler, root)
	if symbols := requestWorkspaceSymbols(t, handler, "hidden"); len(symbols) != 0 {
		t.Errorf("symbols of an ignored file: %+v", symbols)
	}

	openDocument(t, handler, mustURI(t, a), aText)
	if warn := waitForPublish(t, notifier, mustURI(t, a), 1); warn.Diagnostics[0].Code != "untracked-import" {
		t.Errorf("import of an ignored file: %+v, want untracked-import", warn.Diagnostics)
	}

	openDocument(t, handler, mustURI(t, inside), insideText)
	if err := handler.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	var codes []string
	for uri := mustURI(t, inside); len(notifier.messages) > 0; {
		if published := <-notifier.messages; published.URI == uri {
			codes = nil
			for _, d := range published.Diagnostics {
				codes = append(codes, d.Code)
			}
		}
	}
	slices.Sort(codes)
	if got := strings.Join(codes, " "); !strings.Contains(got, "missing-import") || !strings.Contains(got, "unused") || strings.Contains(got, "untracked") {
		t.Errorf("open ignored file: codes %q, want missing-import and unused ones, no untracked ones", got)
	}

	ask := func(method, path, text, at string) any {
		t.Helper()
		result, err := handler.Handle(context.Background(), method, mustJSON(t, map[string]any{
			"textDocument": map[string]any{"uri": mustURI(t, path)},
			"position":     map[string]any{"line": 0, "character": strings.Index(text, at) + 1},
		}))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return result
	}
	jump := func(path, text, at, target string) {
		t.Helper()
		location, ok := ask(lsp.MethodTextDocumentDefinition, path, text, at).(*Location)
		if !ok || location.URI != mustURI(t, target) {
			t.Errorf("definition at %s in %s = %+v, want %s", at, path, location, target)
		}
	}
	jump(a, aText, "./out/other.nix", other)
	jump(a, aText, "hidden", other)
	jump(inside, insideText, "./other.nix", other)
	jump(inside, insideText, "hidden", other)
	jump(inside, insideText, "../a.nix", a)
	if hover := fmt.Sprintf("%+v", ask(lsp.MethodTextDocumentHover, inside, insideText, "used.hidden")); !strings.Contains(hover, "used") {
		t.Errorf("hover in an open ignored file = %s", hover)
	}
	if items := string(mustJSON(t, ask(lsp.MethodTextDocumentCompletion, inside, insideText, "us ]"))); !strings.Contains(items, `"used"`) {
		t.Errorf("completion in an open ignored file = %s", items)
	}
}
