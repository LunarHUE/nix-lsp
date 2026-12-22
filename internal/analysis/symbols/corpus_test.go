package symbols

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// TestScanCorpus compares Scan with the tree on every file under
// $NIXLS_CORPUS/repos.
func TestScanCorpus(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	paths := make(chan string)
	var files, unsure atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for path := range paths {
				src, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				files.Add(1)
				if !check(t, path, src) && unsure.Add(1) <= 20 {
					t.Logf("not sure, or broken: %s", path)
				}
			}
		})
	}
	_ = filepath.WalkDir(filepath.Join(dir, "repos"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && filepath.Ext(path) == ".nix" {
			paths <- path
		}
		return nil
	})
	close(paths)
	workers.Wait()
	t.Logf("%d files, %d left to the tree", files.Load(), unsure.Load())
	if unsure.Load()*50 > files.Load() {
		t.Error("Scan leaves more than 2% of the files to the tree")
	}
}
