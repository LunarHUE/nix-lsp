package mistakes

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCorpus logs every finding in the repositories under $NIXLS_CORPUS/repos for
// a person to read, and the cost of finding them. It treats every file as a
// module, which can only add findings. It fails when a quick fix breaks a file or
// leaves the mistake in place.
func TestCorpus(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	f, err := os.Open(filepath.Join(dir, "data", "nixos-unstable-options.json.br"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the corpus has no options data")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	index, err := options.Parse(brotli.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Module: true, Data: index}

	// nixpkgs is most of the files, so it runs apart from the others.
	t.Run("nixpkgs", func(t *testing.T) { runCorpus(t, filepath.Join(dir, "repos"), opts, true) })
	t.Run("others", func(t *testing.T) { runCorpus(t, filepath.Join(dir, "repos"), opts, false) })
}

const corpusWorkers = 3

func runCorpus(t *testing.T, root string, opts Options, nixpkgs bool) {
	type parsed struct {
		path string
		src  []byte
		tree *syntax.Tree
		file *scopes.File
	}
	var batch []parsed
	var spent, parsing time.Duration
	var mallocs, allocated uint64
	var slowest time.Duration
	var slowestPath string
	files, size := 0, 0
	counts, refs := map[string]int{}, map[string]int{}
	flush := func() {
		start := time.Now()
		var wait sync.WaitGroup
		for worker := range corpusWorkers {
			wait.Go(func() {
				for i := worker; i < len(batch); i += corpusWorkers {
					p := &batch[i]
					if p.tree, _ = syntax.Parse(p.src); p.tree != nil {
						p.file = scopes.Analyze(p.tree)
					}
				}
			})
		}
		wait.Wait()
		parsing += time.Since(start)
		found := make([][]Finding, len(batch))
		paths := make([]int, len(batch))
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start = time.Now()
		for i, p := range batch {
			one := time.Now()
			found[i] = Check(p.tree, p.file, opts)
			paths[i] = len(FileRefs(p.tree))
			if d := time.Since(one); d > slowest {
				slowest, slowestPath = d, p.path
			}
		}
		spent += time.Since(start)
		runtime.ReadMemStats(&after)
		mallocs += after.Mallocs - before.Mallocs
		allocated += after.TotalAlloc - before.TotalAlloc
		for i, p := range batch {
			if paths[i] > 0 {
				for _, ref := range FileRefs(p.tree) {
					info, err := os.Stat(filepath.Join(filepath.Dir(p.path), ref.Literal))
					switch {
					case err != nil:
						refs["missing"]++
					case info.Mode().IsRegular():
						refs["regular"]++
					default:
						refs["directory"]++
					}
				}
			}
			for _, f := range found[i] {
				counts[f.Code]++
				rel, _ := filepath.Rel(root, p.path)
				lines := strings.Split(string(p.src), "\n")
				t.Logf("%s %s:%d fix=%v | %s | %s", f.Code, rel, f.Range.Start.Line+1, len(f.Edits) > 0,
					strings.TrimSpace(lines[f.Range.Start.Line]), f.Message)
				if len(f.Edits) == 0 {
					continue
				}
				fixed, ok := applied(string(p.src), f.Edits)
				tree, err := syntax.Parse([]byte(fixed))
				if !ok || err != nil || tree.ErrorCount() > p.tree.ErrorCount() {
					t.Errorf("the fix breaks %s", rel)
					continue
				}
				if left := Check(tree, scopes.Analyze(tree), opts); len(left) >= len(found[i]) {
					t.Errorf("the fix leaves the mistake in %s", rel)
				}
			}
		}
		batch = batch[:0]
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && filepath.Dir(path) == root && (d.Name() == "NixOS__nixpkgs") != nixpkgs {
			return fs.SkipDir
		}
		if !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		size += len(src)
		if batch = append(batch, parsed{path: path, src: src}); len(batch) == 200 {
			flush()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	flush()
	if files == 0 {
		t.Fatal("no files")
	}
	codes := []string{CodeImportsUsesConfig, CodeMixedModule, CodeListCallNeedsParens, CodeOverlaySelfReference, CodeSystemdWrongSection, CodeUnknownSystemdSetting}
	for _, code := range codes {
		t.Logf("%-24s %d", code, counts[code])
	}
	for _, kind := range slices.Sorted(func(yield func(string) bool) {
		for kind := range refs {
			if !yield(kind) {
				return
			}
		}
	}) {
		t.Logf("%-24s %d %s", CodeUntrackedFile+" paths", refs[kind], kind)
	}
	n := time.Duration(files)
	t.Logf("%d files, %d KB: %v and %d allocations (%d bytes) a file; parsing and scopes take %v on three threads; slowest %v %s",
		files, size>>10, spent/n, mallocs/uint64(files), allocated/uint64(files), parsing/n, slowest, slowestPath)
}
