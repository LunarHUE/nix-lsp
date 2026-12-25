package units

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCorpus looks for misspelled units in every repository under $NIXLS_CORPUS/repos.
// The corpus is working code, so each finding is wrong until somebody has looked at it.
// The second round is stricter. It does without the table of the units in nixpkgs, which
// has every name in the corpus copy of nixpkgs, and without the computed names, as a
// single unknown one there would silence all the rest.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	repos, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil || len(repos) == 0 {
		t.Fatalf("no repositories: %v", err)
	}
	table := knownText
	defer func() { knownText = table }()
	for _, repo := range repos {
		files, sources := readUnits(t, filepath.Join(dir, "repos", repo.Name()))
		for _, strict := range []bool{false, true} {
			knownText = table
			if strict {
				knownText = "~\n"
				for _, file := range files {
					file.Open = nil
				}
			}
			index := NewIndex(files)
			asked := 0
			for path, file := range files {
				typos, ask := file.Typos(path, sources[path], index, func(string) bool { return true })
				if ask {
					asked++
				}
				for _, typo := range typos {
					t.Errorf("%s/%s:%d: %s, not %s", repo.Name(), path, typo.Ref.Range.Start.Line+1, typo.Right, typo.Ref.Text)
				}
			}
			if asked > 0 {
				t.Logf("%-45s %4d of %4d files have names to look at, strict: %t", repo.Name(), asked, len(files), strict)
			}
		}
	}
}

// readUnits reads the files under root that say something about units.
func readUnits(t *testing.T, root string) (files map[string]*File, sources map[string][]byte) {
	files, sources = map[string]*File{}, map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil || !MayHave(source) || len(source) > 1<<20 {
			return err
		}
		tree, err := syntax.Parse(source)
		if err != nil || tree.Root().HasError() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		files[rel], sources[rel] = Extract(tree, scopes.Analyze(tree)), source
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files, sources
}
