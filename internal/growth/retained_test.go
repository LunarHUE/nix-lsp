package growth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// maxRetained is what a closed file without diagnostics may cost in live heap
// once indexing is done, beside maxPerName for each name in it. Its path and URI
// alone are about 250 bytes.
const maxRetained = 1500

// maxPerName leaves room for the filter that lets a search for uses skip the file.
const maxPerName = 2

// TestRetainedPerClosedFile indexes files of 8 KB and of 64 KB. Neither may keep
// more than maxRetained bytes each and maxPerName for each name, so no text, tree or
// scope stays behind.
func TestRetainedPerClosedFile(t *testing.T) {
	const files = 60
	for _, count := range []int{200, 1600} {
		dir := t.TempDir()
		source := []byte("{ q }:\n{\n" + lines(count, "  /* a comment */\n  x# = [ q ./f0.nix ];\n") + "}\n")
		for i := range files {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.nix", i)), source, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The first index also fills caches that are shared by every workspace.
		index(t, dir)
		before := liveHeap()
		handler := openWorkspace(t, dir)
		// What is only late to go away goes within a few tries. What a file keeps stays.
		// On a busy machine the text of one file can stay too, however many there are.
		retained := func() (bytes int) {
			for range 5 {
				if bytes = (liveHeap() - before - len(source)) / files; bytes <= maxRetained {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			return bytes
		}
		indexed := retained()
		// A workspace symbol search reads every closed file again.
		if _, err := handler.Handle(context.Background(), lsp.MethodWorkspaceSymbol, json.RawMessage(`{"query":"no such name"}`)); err != nil {
			t.Fatal(err)
		}
		searched := retained()
		handler.Close()
		t.Logf("%d bytes of source: %d bytes retained per file after indexing, %d after a symbol search", len(source), indexed, searched)
		if limit := maxRetained + count*maxPerName; indexed > limit || searched > limit {
			t.Errorf("a closed file of %d bytes keeps %d bytes after indexing and %d after a symbol search, want at most %d",
				len(source), indexed, searched, limit)
		}
	}
}

func liveHeap() int {
	// The second collection frees what finalizers released after the first.
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int(stats.HeapAlloc)
}
