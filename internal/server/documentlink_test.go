package server

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDocumentLinks(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	for _, file := range []string{"b c.nix", "dir/default.nix", "dir/sub/x.nix", "home/h.nix"} {
		writeFile(t, filepath.Join(root, file), "1")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the same on Windows
	if err := os.Symlink("dir", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "b.nix"), "1")
	handler := NewHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)

	// A path that starts with a drive letter is not a path in Nix.
	absolute := filepath.ToSlash(filepath.Join(root, "b.nix"))
	if runtime.GOOS == "windows" {
		absolute = ""
	}
	source := `[ ./b.nix ./dir ./dir/sub ./absent.nix ~/h.nix ./link ` + absolute + ` ./b.nix
  "é https://a.example/x." ]`
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	openDocument(t, handler, uri, source)
	result, err := handler.Handle(context.Background(), "textDocument/documentLink",
		mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}))
	if err != nil {
		t.Fatal(err)
	}
	links, ok := result.([]DocumentLink)
	if !ok {
		t.Fatalf("result = %T", result)
	}
	var got []string
	for _, link := range links {
		text := source[offsetOf(t, source, link.Range.Start):offsetOf(t, source, link.Range.End)]
		got = append(got, text+" -> "+link.Target)
	}
	b := mustURI(t, filepath.Join(root, "b.nix"))
	want := []string{
		"./b.nix -> " + b,
		"./dir -> " + mustURI(t, filepath.Join(root, "dir", "default.nix")),
		"~/h.nix -> " + mustURI(t, filepath.Join(home, "h.nix")),
		"./link -> " + mustURI(t, filepath.Join(root, "link", "default.nix")),
		absolute + " -> " + b,
		"./b.nix -> " + b,
		"https://a.example/x -> https://a.example/x",
	}
	if absolute == "" {
		want = slices.DeleteFunc(want, func(link string) bool { return strings.HasPrefix(link, " -> ") })
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	ask := func(uri string) (any, error) {
		return handler.Handle(context.Background(), "textDocument/documentLink",
			mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}))
	}
	if result, err := ask(mustURI(t, filepath.Join(root, "none.nix"))); err != nil || string(mustJSON(t, result)) != "[]" {
		t.Errorf("a missing file: got %v and error %v, want an empty list", result, err)
	}
	_, err = ask("untitled:a")
	assertInvalidParams(t, err)
}
