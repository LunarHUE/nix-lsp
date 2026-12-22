package outputs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCorpus looks up every use of a flake's own outputs in the repositories
// under $NIXLS_CORPUS/repos. It logs each answer for a person to read. A file
// belongs to the closest flake.nix above it.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	root := filepath.Join(dir, "repos")
	repos, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var lock sync.Mutex
	total := map[string]int{}
	var refTime, findTime time.Duration
	t.Cleanup(func() {
		t.Logf("TOTAL %v, finding references took %v, locating them %v with parsing", total, refTime, findTime)
		if total["references"] == 0 {
			t.Error("no references")
		}
	})
	for _, repo := range repos {
		// nixpkgs is most of the files and hardly refers to its own flake.
		if repo.Name() == "NixOS__nixpkgs" {
			continue
		}
		t.Run(repo.Name(), func(t *testing.T) {
			t.Parallel()
			counts, inRefs, inFind := corpusRepo(t, root, repo.Name())
			lock.Lock()
			defer lock.Unlock()
			for name, n := range counts {
				total[name] += n
			}
			refTime += inRefs
			findTime += inFind
		})
	}
}

func corpusRepo(t *testing.T, root, repo string) (total map[string]int, refTime, findTime time.Duration) {
	total = map[string]int{}
	type parsed struct {
		tree *syntax.Tree
		file *scopes.File
	}
	cache := map[string]parsed{}
	open := func(path string) (string, *syntax.Tree, *scopes.File) {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			path = filepath.Join(path, "default.nix")
		}
		p, ok := cache[path]
		if !ok {
			if source, err := os.ReadFile(path); err == nil {
				p.tree, _ = syntax.Parse(source)
				p.file = scopes.Analyze(p.tree)
			}
			cache[path] = p
		}
		return path, p.tree, p.file
	}
	answers := map[string][]Location{}
	err := filepath.WalkDir(filepath.Join(root, repo), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total["files"]++
		if !strings.Contains(string(source), "self") && !strings.Contains(string(source), "outputs") {
			return nil
		}
		tree, err := syntax.Parse(source)
		if err != nil {
			return err
		}
		file := scopes.Analyze(tree)
		start := time.Now()
		refs := References(tree, file)
		refTime += time.Since(start)
		if len(refs) == 0 {
			return nil
		}
		flake := closestFlake(root, path)
		at := func(p string, r syntax.Range) string {
			rel, _ := filepath.Rel(root, p)
			return fmt.Sprintf("%s:%d:%d", rel, r.Start.Line+1, r.Start.Character+1)
		}
		for _, r := range refs {
			total["references"]++
			name := strings.Join(r.Path, ".")
			if flake == "" {
				total["no flake"]++
				t.Logf("NOFLAKE %s %s", at(path, r.Base), name)
				continue
			}
			var found []Location
			n := len(r.Path)
			// The end of the path is often inside the output's own value.
			for ; n > 0 && len(found) == 0; n-- {
				key := flake + " " + strings.Join(r.Path[:n], ".")
				locations, ok := answers[key]
				if !ok {
					start := time.Now()
					locations = Locate(flake, r.Path[:n], open)
					findTime += time.Since(start)
					answers[key] = locations
				}
				found = locations
			}
			depth := 2
			if isPerSystem(r.Path[0]) {
				depth = 3
			}
			switch depth = min(depth, len(r.Path)); {
			case len(found) == 0:
				total["not found"]++
				t.Logf("NONE %s %s", at(path, r.Base), name)
			case n+1 < depth:
				total["found in part"]++
				t.Logf("PART %s %s | %d of %d | %s", at(path, r.Base), name, n+1, len(r.Path), at(found[0].Path, found[0].Range))
			default:
				total["found"]++
				_, tree, _ := open(found[0].Path)
				line := strings.Split(string(tree.Content()), "\n")[found[0].Range.Start.Line]
				t.Logf("FOUND %s %s | %d of %d, %d places | %s | %s", at(path, r.Base), name, n+1, len(r.Path), len(found), at(found[0].Path, found[0].Range), strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total, refTime, findTime
}

func closestFlake(root, path string) string {
	for dir := filepath.Dir(path); dir != root; dir = filepath.Dir(dir) {
		flake := filepath.Join(dir, "flake.nix")
		if _, err := os.Stat(flake); err == nil {
			return flake
		}
	}
	return ""
}
