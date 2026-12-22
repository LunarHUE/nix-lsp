package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// checkArguments compares maybeArgument at every offset of the document at uri with
// what the tokens say, and returns the number of arguments.
func checkArguments(t *testing.T, h *Handler, uri string) (arguments, skipped int) {
	t.Helper()
	ctx := context.Background()
	doc, err := h.document(ctx, uri)
	if err != nil || doc == nil {
		t.Fatal(doc, err)
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src := doc.tree.Content()
	for at := 0; at <= len(src); at++ {
		at = signature.WordEnd(src, at)
		help, ok := h.callAt(ctx, doc, file, at)
		ok = ok && help.Formal >= 0 && help.Set.Naming && help.Set.Word.Start != at
		maybe := maybeArgument(doc.tree, at)
		if ok && !maybe {
			t.Errorf("%s: the argument that ends at %d is not found in\n%s", uri, at, src[:at])
		}
		if ok {
			arguments++
		}
		if !maybe {
			skipped++
		}
	}
	return arguments, skipped
}

// The counts are what callAt finds. It does not know names in quotes.
func TestMaybeArgument(t *testing.T) {
	for src, want := range map[string]int{
		"import ./pkg.nix { port = 1; host = 2; }¦":                                            2,
		"{ pkgs }: { a = pkgs.callPackage ./pkg.nix { host = { b.c = 1; }; }; port = 2; }¦":    1,
		"{ pkgs }: pkgs.callPackage ./pkg.nix (rec { \"host\" = 1; port = [ (x: x) ]; })¦":     1,
		"import ./pkg.nix (if a then { host = 1; } else { inherit host; port.a = 1; })¦":       2,
		"let host = 1; f = import ./pkg.nix; in { port = f { inherit port; host = host; }; }¦": 1,
		"import ./pkg.nix <| { host = 1; }¦":                                                   0,
		"import ./pkg.nix { host = 1; ??? port = 2; }¦":                                        1,
	} {
		h, uri, _ := callFixture(t, src)
		arguments, skipped := checkArguments(t, h, uri)
		if arguments != want {
			t.Errorf("%s: %d arguments, want %d", src, arguments, want)
		}
		if broken, err := syntax.Parse([]byte(src[:len(src)-len("¦")])); err != nil || skipped == 0 && !broken.Root().HasError() {
			t.Errorf("%s: no offset was ruled out, %v", src, err)
		}
	}
}

// TestMaybeArgumentOnCorpus does it for the small files of a corpus.
func TestMaybeArgumentOnCorpus(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory")
	}
	files, _ := filepath.Glob(filepath.Join(corpus, "repos", "*", "*", "*.nix"))
	h := newTestHandler()
	defer h.Close()
	total, seen := 0, 0
	for _, path := range files {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > 3000 || seen == 400 {
			continue
		}
		seen++
		arguments, _ := checkArguments(t, h, mustURI(t, path))
		total += arguments
	}
	t.Logf("%d arguments in %d files", total, seen)
}
