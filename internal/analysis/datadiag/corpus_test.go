package datadiag

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCorpusPackages checks the unstable packages file under $NIXLS_CORPUS/data
// against the list of known names and the repositories under $NIXLS_CORPUS/repos.
func TestCorpusPackages(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	f, err := os.Open(filepath.Join(dir, "data", "nixos-unstable-packages.json.br"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the corpus has no packages data")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	index, err := packages.ParseStream(brotli.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	data := snapshotOf(index)

	t.Run("valid names", func(t *testing.T) {
		list, err := os.ReadFile(filepath.Join("..", "packages", "names.txt"))
		if err != nil {
			t.Fatal(err)
		}
		var src strings.Builder
		for line := range strings.Lines(string(list)) {
			if !strings.HasPrefix(line, "#") {
				fmt.Fprintf(&src, "pkgs.%q\n", strings.TrimSpace(line))
			}
		}
		for _, d := range PackageDiagnostics(mustParse(t, "[\n"+src.String()+"]"), data) {
			t.Errorf("valid name flagged: %s", d.Message)
		}
		// The control shows that quoted names reach the check.
		if d := PackageDiagnostics(mustParse(t, `[ pkgs."ripgrpe" ]`), data); len(d) != 1 {
			t.Errorf("typo control = %+v, want one diagnostic", d)
		}
	})

	t.Run("completion", func(t *testing.T) {
		const limit = 100
		all, _ := index.Children(nil, "", index.Len())
		count := map[string]int{}
		for _, c := range all {
			for n := 1; n <= min(6, len(c.Name)); n++ {
				count[c.Name[:n]]++
			}
		}
		for prefix, n := range count {
			got, more := index.Children(nil, prefix, limit)
			if len(got) != min(limit, n) || more != (n > limit) {
				t.Errorf("Children(%q) = %d, more %v; %d names have the prefix", prefix, len(got), more, n)
			}
		}
		t.Logf("%d prefixes of %d names", len(count), len(all))
	})

	t.Run("repositories", func(t *testing.T) {
		files, warnings := 0, map[string]int{}
		err := filepath.WalkDir(filepath.Join(dir, "repos"), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "NixOS__nixpkgs" {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !strings.Contains(string(src), "pkgs.") {
				return nil
			}
			tree, err := syntax.Parse(src)
			if err != nil || tree.Root().HasError() {
				return nil
			}
			files++
			for _, d := range PackageDiagnostics(tree, data) {
				warnings[d.Message]++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for message, n := range warnings {
			total += n
			t.Logf("%4d %s", n, message)
		}
		t.Logf("%d warnings, %d distinct, in %d files", total, len(warnings), files)
	})
}
