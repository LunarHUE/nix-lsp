package server

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// askAt sends a request about a position and returns its result as JSON.
func askAt(t *testing.T, handler *Handler, method, uri string, line, character int, newName string) (string, error) {
	t.Helper()
	at := map[string]any{"line": line, "character": character}
	result, err := handler.Handle(context.Background(), method, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri}, "position": at, "positions": []any{at, at}, "newName": newName,
	}))
	if err != nil {
		return "", err
	}
	return string(mustJSON(t, result)), nil
}

func wantRefusal(t *testing.T, err error, why string) {
	t.Helper()
	var response *lsp.ResponseError
	if !errors.As(err, &response) || response.Code != -32803 || !strings.Contains(response.Message, why) {
		t.Errorf("got error %v, want a refusal that mentions %q", err, why)
	}
}

func TestRenameInOneFile(t *testing.T) {
	handler := NewHandler()
	defer handler.Close()
	uri := mustURI(t, filepath.Join(t.TempDir(), "a.nix"))
	openDocument(t, handler, uri, "let s = \"😀\"; x = 1; in\n{ inherit x; y = map; }")

	got, err := askAt(t, handler, lsp.MethodTextDocumentPrepareRename, uri, 1, 10, "")
	want := `{"range":{"start":{"line":1,"character":10},"end":{"line":1,"character":11}},"placeholder":"x"}`
	if err != nil || got != want {
		t.Errorf("prepareRename = %s, %v, want %s", got, err, want)
	}
	if got, err := askAt(t, handler, lsp.MethodTextDocumentPrepareRename, uri, 1, 0, ""); err != nil || got != "null" {
		t.Errorf("prepareRename on punctuation = %s, %v, want null", got, err)
	}
	_, err = askAt(t, handler, lsp.MethodTextDocumentPrepareRename, uri, 1, 18, "")
	wantRefusal(t, err, "built into Nix")

	got, err = askAt(t, handler, lsp.MethodTextDocumentRename, uri, 1, 10, "n")
	if err != nil {
		t.Fatal(err)
	}
	var result WorkspaceEdit
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	if edits := result.Changes[uri]; len(result.Changes) != 1 || len(edits) == 0 || !strings.Contains(got, `"start":{"line":0,"character":14}`) || !strings.Contains(got, `"newText":"x = n"`) {
		t.Errorf("rename = %s", got)
	}
	_, err = askAt(t, handler, lsp.MethodTextDocumentRename, uri, 1, 10, "in")
	wantRefusal(t, err, "keyword")
}

func TestRenameArgumentInCallers(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ }")
	writeFile(t, filepath.Join(root, "f.nix"), "{ x }: x")
	writeFile(t, filepath.Join(root, "a.nix"), "1")
	writeFile(t, filepath.Join(root, "b.nix"), "\"é\" + import ./f.nix { x = 1; }")
	handler := NewHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	uri := mustURI(t, filepath.Join(root, "f.nix"))
	other := mustURI(t, filepath.Join(root, "b.nix"))

	got, err := askAt(t, handler, lsp.MethodTextDocumentRename, uri, 0, 2, "n")
	want := `"` + other + `":[{"range":{"start":{"line":0,"character":23},"end":{"line":0,"character":24}},"newText":"n"}]`
	if err != nil || !strings.Contains(got, want) || !strings.Contains(got, uri) {
		t.Errorf("rename = %s, %v, want it to hold %s", got, err, want)
	}
	// An open buffer counts, not the file on disk.
	openDocument(t, handler, mustURI(t, filepath.Join(root, "a.nix")), "import ./f.nix")
	_, err = askAt(t, handler, lsp.MethodTextDocumentRename, uri, 0, 2, "n")
	wantRefusal(t, err, "a.nix")
}

func TestRenameArgumentWithoutWorkspace(t *testing.T) {
	handler := NewHandler()
	defer handler.Close()
	uri := mustURI(t, filepath.Join(t.TempDir(), "f.nix"))
	openDocument(t, handler, uri, "{ x }: x")
	_, err := askAt(t, handler, lsp.MethodTextDocumentRename, uri, 0, 2, "n")
	wantRefusal(t, err, "callers")
}

func TestSelectionRange(t *testing.T) {
	handler := NewHandler()
	defer handler.Close()
	uri := mustURI(t, filepath.Join(t.TempDir(), "a.nix"))
	one := func(start, end string) string {
		return `"range":{"start":{"line":0,"character":` + start + `},"end":{"line":0,"character":` + end + `}}`
	}
	openDocument(t, handler, uri, "[ (x) ]")
	got, err := askAt(t, handler, lsp.MethodTextDocumentSelectionRange, uri, 0, 3, "")
	single := `{` + one("3", "4") + `,"parent":{` + one("2", "5") + `,"parent":{` + one("0", "7") + `}}}`
	if want := `[` + single + `,` + single + `]`; err != nil || got != want {
		t.Errorf("selectionRange = %s, %v, want %s", got, err, want)
	}
	// Every position needs an answer, even in an empty file.
	openDocument(t, handler, uri, "")
	got, err = askAt(t, handler, lsp.MethodTextDocumentSelectionRange, uri, 0, 0, "")
	if want := `[{` + one("0", "0") + `},{` + one("0", "0") + `}]`; err != nil || got != want {
		t.Errorf("selectionRange in an empty file = %s, %v, want %s", got, err, want)
	}
}
