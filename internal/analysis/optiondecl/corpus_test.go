package optiondecl

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestNixpkgsModules reads nixpkgs' own modules and compares them with the list that
// nixpkgs' tools made of them. NIXLS_CORPUS is the folder with the repositories and
// NIXLS_OPTIONS the options.json.br of the same channel.
func TestNixpkgsModules(t *testing.T) {
	corpus, list := os.Getenv("NIXLS_CORPUS"), os.Getenv("NIXLS_OPTIONS")
	if corpus == "" || list == "" {
		t.Skip("NIXLS_CORPUS and NIXLS_OPTIONS are not set")
	}
	file, err := os.Open(list)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	index, err := options.Parse(brotli.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	load := func(path string) *Source {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			path = filepath.Join(path, "default.nix")
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		tree, err := syntax.Parse(content)
		if err != nil {
			return nil
		}
		return &Source{Path: path, Tree: tree}
	}
	work := Workspace{Load: load, Helper: func(string) []*Source { return nil }}
	var docs []options.Doc
	parts := map[string]bool{}
	var spent time.Duration
	var mu sync.Mutex
	paths := make(chan string)
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			for path := range paths {
				src := load(path)
				start := time.Now()
				result := Extract(src, work)
				took := time.Since(start)
				mu.Lock()
				spent += took
				if took > 200*time.Millisecond {
					t.Logf("%v %s", took, path)
				}
				docs = append(docs, result.Options...)
				for _, part := range result.Parts {
					parts[part] = true
				}
				mu.Unlock()
			}
		})
	}
	err = filepath.WalkDir(filepath.Join(corpus, "repos", "NixOS__nixpkgs", "nixos", "modules"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(path) == ".nix" {
			paths <- path
		}
		return err
	})
	close(paths)
	workers.Wait()
	if err != nil {
		t.Fatal(err)
	}
	docs = slices.DeleteFunc(docs, func(d options.Doc) bool { return parts[d.Declarations[0]] })
	counts := map[string]int{}
	differ := func(what string, d options.Doc, want string) {
		counts[what]++
		if counts[what]%40 == 1 && counts[what] < 1200 {
			t.Logf("%s: %s in %s: got %q, want %q", what, strings.Join(d.Loc, "."), filepath.Base(d.Declarations[0]), pick(d, what), want)
		}
	}
	for _, d := range docs {
		want, ok := index.Lookup(d.Loc)
		if !ok || !slices.Equal(want.Loc, d.Loc) {
			differ("path", d, "")
			continue
		}
		counts["found"]++
		if d.Type != want.Type {
			differ("type", d, want.Type)
		}
		if strings.TrimSpace(want.Description) != d.Description {
			differ("description", d, want.Description)
		}
		if d.Default == "" && !d.DefaultUnknown && want.Default != "" || d.Default != "" && want.Default == "" {
			differ("default", d, want.Default)
		}
	}
	t.Logf("%d options in the list, %d found by reading, counts %v, %v in total", index.Len(), len(docs), counts, spent)
}

func pick(d options.Doc, what string) string {
	switch what {
	case "type":
		return d.Type
	case "description":
		return d.Description
	case "default":
		return d.Default
	}
	return ""
}
