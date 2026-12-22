package scopes

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCorpusNameSources asks where every name in $NIXLS_CORPUS/repos comes from,
// nixpkgs left out, and checks that each range holds what the text says.
func TestCorpusNameSources(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	kinds := map[NameSourceKind]int{}
	files, names, silent, several := 0, 0, 0, 0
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
		tree, err := syntax.Parse(src)
		if err != nil || tree.Root().HasError() {
			return err
		}
		files++
		file := Analyze(tree)
		for _, ref := range file.References {
			names++
			sources := file.NameSources(ref.Range.Start)
			switch {
			case len(sources) == 0:
				silent++
				if ref.Target != nil {
					t.Errorf("%s: nothing about %q, which resolves", path, ref.Name)
				}
			case len(sources) > 1:
				several++
			}
			for _, s := range sources {
				kinds[s.Kind]++
				text := string(src[tree.OffsetAt(s.Range.Start):tree.OffsetAt(s.Range.End)])
				if s.Kind == SourceBuiltin {
					continue
				}
				if s.Kind == SourceWith && !strings.HasPrefix(text, "with") || s.Kind != SourceWith && strings.Trim(text, `${"}`) != ref.Name {
					t.Errorf("%s: %q comes %s, but the range holds %q", path, ref.Name, s.Text, text)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d names in %d files: %d without an answer, %d with several, sources by kind %v", names, files, silent, several, kinds)
}
