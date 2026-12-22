package ignore

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// shape returns the kinds and the leaf texts of a tree, comments left out. The
// number of children after each kind makes it unambiguous.
func shape(tree *syntax.Tree) string {
	var b strings.Builder
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() == "comment" {
			return false
		}
		children := len(n.NamedChildren())
		fmt.Fprint(&b, n.Kind(), children, " ")
		if children == 0 {
			fmt.Fprintf(&b, "%q ", n.Text())
		}
		return true
	})
	return b.String()
}

func unusedBindings(tree *syntax.Tree) []syntax.Diagnostic {
	return slices.DeleteFunc(static.BindingDiagnostics(scopes.Analyze(tree), tree), func(d syntax.Diagnostic) bool {
		return d.Code != unused
	})
}

// nixpkgsShare is how many nixpkgs files stand behind each one that is tested.
// nixpkgs is most of the corpus, and all of it takes many minutes.
const nixpkgsShare = 20

// TestCorpus silences every unused binding under $NIXLS_CORPUS/repos, one edit at
// a time, and checks that the edit only changed comments.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	paths := make(chan string)
	var mu sync.Mutex
	count := map[string]int{}
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for path := range paths {
				got := checkFile(t, path)
				mu.Lock()
				for k, n := range got {
					count[k] += n
				}
				mu.Unlock()
			}
		})
	}
	nixpkgs := 0
	err := filepath.WalkDir(filepath.Join(dir, "repos"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && filepath.Ext(path) == ".nix" {
			if strings.Contains(path, "/NixOS__nixpkgs/") {
				if nixpkgs++; nixpkgs%nixpkgsShare != 0 {
					return nil
				}
			}
			paths <- path
		}
		return err
	})
	close(paths)
	workers.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if count["silenced"] == 0 {
		t.Error("no unused binding found")
	}
	t.Log(count)
}

func checkFile(t *testing.T, path string) map[string]int {
	count := map[string]int{}
	src, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return count
	}
	if !bytes.Contains(src, []byte("let")) {
		count["files without let"]++
		return count
	}
	tree := parse(t, string(src))
	if tree.Root().HasError() {
		count["files with syntax errors"]++
		return count
	}
	count["files"]++
	rules := Parse(tree)
	diagnostics := unusedBindings(tree)
	left := rules.Filter(diagnostics)
	count["silenced already"] += len(diagnostics) - len(left)
	if len(left) == 0 {
		return count
	}
	before := shape(tree)
	for _, d := range left {
		edits, ok := Insert(tree, d)
		if !ok {
			count["refused"]++
			t.Logf("refused %s:%d", path, d.Range.Start.Line+1)
			continue
		}
		edited, ok := edit.Apply(src, edits)
		if !ok {
			t.Errorf("%s: edits do not apply", path)
			continue
		}
		after := parse(t, string(edited))
		if shape(after) != before {
			t.Errorf("%s:%d: the edit changed the code", path, d.Range.Start.Line+1)
		}
		all := unusedBindings(after)
		if len(all) != len(diagnostics) {
			t.Errorf("%s: %d diagnostics became %d", path, len(diagnostics), len(all))
			continue
		}
		// The same binding is at the same index, because only comments changed.
		i := slices.Index(diagnostics, d)
		if slices.Contains(Parse(after).Filter(all), all[i]) {
			t.Errorf("%s:%d: %s is not silenced", path, d.Range.Start.Line+1, d.Message)
		}
		count["silenced"]++
	}
	return count
}
