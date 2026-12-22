package server

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// checkUses compares the uses of the name at pos with those that a search finds that
// reads every file. It returns how many there are.
func checkUses(t *testing.T, h *Handler, uri string, pos syntax.Position) int {
	t.Helper()
	doc, err := h.document(context.Background(), uri)
	if err != nil {
		t.Fatal(err)
	}
	if doc == nil {
		return 0
	}
	got, err := h.usesElsewhere(context.Background(), doc, pos, true)
	if err != nil {
		t.Fatal(err)
	}
	doc.names = nil
	want, err := h.usesElsewhere(context.Background(), doc, pos, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("uses at %s:%d:%d:\n%v\nwithout the filter:\n%v", uri, pos.Line, pos.Character, got, want)
	}
	return len(got)
}

// randomUses returns a file of the folder d0, d1 or d2 that defines names and uses
// those of other files.
func randomUses(r *rand.Rand) string {
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	name := func() string {
		return pick("zlib", "version", "enable", "a", `"a-b"`, `"a\-b"`, `"q r"`, "outputs", "self", `${"zlib"}`, "b'")
	}
	file := func() string {
		return pick("./.", "../.", "../d0", "../d1/.", "./f1.nix", "../d2/f0.nix", "./default.nix", "../d1/default.nix", "../d0/../d1", "../flake.nix", "./../d2/default.nix")
	}
	lines := []string{pick("{", "{ lib, self, zlib, ... }: {", "{ config, outputs, ... }: rec {", "{ outputs }: {", "inputs: {")}
	for i := range 1 + r.IntN(6) {
		lines = append(lines, fmt.Sprintf(pick(
			"  %[1]s = 1; # %[2]s",
			"  x%[4]d = (import %[3]s).%[1]s;",
			"  x%[4]d = import %[3]s { %[1]s = 2; };",
			"  x%[4]d = callPackage %[3]s { inherit %[1]s; };",
			"  x%[4]d = let p = import %[3]s; in p.%[1]s;",
			"  x%[4]d = { inherit (import %[3]s) %[1]s %[2]s; };",
			"  x%[4]d = self.%[1]s.%[2]s + inputs.self.%[1]s;",
			"  x%[4]d = outputs.%[1]s.%[2]s;",
			"  options.my.%[1]s = lib.mkOption { };",
			"  my.%[1]s = 3;",
			"  config.my.%[1]s = config.my.%[2]s;",
			"  imports = [ %[3]s ];",
		), name(), name(), file(), i))
	}
	if r.IntN(10) > 0 { // a few files are broken
		lines = append(lines, "}")
	}
	return strings.Join(lines, "\n")
}

// The filter hides no use, whatever the editor and other programs do to the files, and
// whether or not the server has heard of it.
func TestReferencesMatchFullSearch(t *testing.T) {
	found := 0
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 5))
			root := t.TempDir()
			path := func() string {
				return filepath.Join(root, fmt.Sprintf("d%d", r.IntN(3)), []string{"f0.nix", "f1.nix", "f2.nix", "f3.nix", "default.nix"}[r.IntN(5)])
			}
			old := time.Now().Add(-time.Hour)
			write := func(path string) {
				writeFile(t, path, randomUses(r))
				if r.IntN(4) > 0 { // otherwise it is too new to be sure of
					old = old.Add(time.Second)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = { self }: { zlib = import ./d0; version = import ./d1/f0.nix { }; a = import ./d2 { }; }; }")
			for range 25 {
				write(path())
			}
			h := newTestHandler()
			initWorkspace(t, h, root)
			settle(t, h)
			open := map[string]int{}
			check := func() {
				p := path()
				uri := mustURI(t, p)
				doc, err := h.document(context.Background(), uri)
				if err != nil || doc == nil {
					return
				}
				lines := strings.Split(string(doc.file.Content()), "\n")
				line := r.IntN(len(lines))
				pos := syntax.Position{Line: line, Character: r.IntN(len(lines[line]) + 1)}
				if r.IntN(8) == 0 {
					pos = syntax.Position{}
				}
				found += checkUses(t, h, uri, pos)
			}
			for range 60 {
				switch p := path(); r.IntN(6) {
				case 0, 1:
					write(p)
					if r.IntN(2) == 0 {
						sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, p), "type": 2}})
					}
				case 2:
					_ = os.Remove(p)
					if r.IntN(2) == 0 {
						sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, p), "type": 2}})
					}
				case 3:
					src := randomUses(r)
					if open[p]++; open[p] == 1 {
						openDocument(t, h, mustURI(t, p), src)
					} else {
						changeText(t, h, mustURI(t, p), open[p], whole(src))
					}
				case 4:
					if open[p] > 0 {
						send(t, h, lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, p)}})
						delete(open, p)
					}
				case 5:
					settle(t, h)
				}
				check()
				check()
			}
			settle(t, h)
			for range 80 {
				check()
			}
		})
	}
	if found < 500 {
		t.Errorf("the searches found only %d uses", found)
	}
}

// TestReferencesFilterOnCorpus is the same on real code.
func TestReferencesFilterOnCorpus(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to compare references with and without the filter")
	}
	for _, repo := range []string{"Mic92__dotfiles", "NotAShelf__nyx", "ryan4yin__nix-config", "nix-community__nixvim", "nix-community__home-manager"} {
		t.Run(repo, func(t *testing.T) {
			handler := newTestHandler()
			defer handler.Close()
			root := filepath.Join(corpus, "repos", repo)
			initWorkspace(t, handler, root)
			if err := handler.WaitIdle(context.Background()); err != nil {
				t.Fatal(err)
			}
			c := usesCheck{t: t, handler: handler, root: root}
			files := nixFiles(handler)
			random := rand.New(rand.NewPCG(7, 7))
			uses, asked := 0, 0
			for start := time.Now(); time.Since(start) < usesBudget && asked < 600; {
				uri, names := c.names(files[random.IntN(len(files))], "binding", "select_expression", "inherit_from", "path_expression", "formal")
				random.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
				for _, at := range append(names[:min(len(names), 5)], syntax.Position{}) {
					uses += checkUses(t, handler, uri, at)
					asked++
				}
			}
			t.Logf("%d files, %d requests, %d uses", len(files), asked, uses)
			if uses == 0 {
				t.Error("no search found a use")
			}
		})
	}
}

func nixFiles(h *Handler) []string {
	var files []string
	for _, path := range h.keeper.State().Files {
		if filepath.Ext(path) == ".nix" {
			files = append(files, path)
		}
	}
	return files
}

// A file can use an output through the name outputs alone, without a path to its file.
func TestReferencesThroughOutputs(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for name, source := range map[string]string{
		"flake.nix":  "{ outputs = { self }: { zlib = 1; }; }",
		"module.nix": "{ outputs, ... }: { x = outputs.zlib; }",
		"other.nix":  "{ outputs = [ 1 ]; zlib = 2; }",
	} {
		writeFile(t, filepath.Join(root, name), source)
		if err := os.Chtimes(filepath.Join(root, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	h := newTestHandler()
	t.Cleanup(h.Close)
	initWorkspace(t, h, root)
	settle(t, h)
	if n := checkUses(t, h, mustURI(t, filepath.Join(root, "flake.nix")), syntax.Position{Line: 0, Character: 25}); n != 2 {
		t.Errorf("%d places, want the definition and its use", n)
	}
}
