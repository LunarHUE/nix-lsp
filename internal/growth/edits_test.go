package growth

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// maxPerFile is how many steps a file that did not change may cost when another
// one is created or deleted: a look at the text of its two imports.
const maxPerFile = 25

// edits counts the steps of one save, one new and one deleted file, and saves of
// half of the files, in a workspace with that many files.
func edits(t *testing.T, files int) (save, create, remove, burst int64) {
	t.Helper()
	dir := workspace(t, files)
	for i := range files {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.nix", i)), []byte("[ (import ./f1.nix) (import ./f2.nix) ]"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handler := openWorkspace(t, dir)
	defer handler.Close()
	report := func(names ...string) int64 {
		changes := []map[string]any{}
		for _, name := range names {
			uri, err := vfs.PathToURI(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			changes = append(changes, map[string]any{"uri": uri, "type": 2})
		}
		params, err := json.Marshal(map[string]any{"changes": changes})
		if err != nil {
			t.Fatal(err)
		}
		before := steps.Load()
		if _, err := handler.Handle(context.Background(), lsp.MethodWorkspaceDidChangeWatchedFiles, params); err != nil {
			t.Fatal(err)
		}
		if err := handler.WaitIdle(context.Background()); err != nil {
			t.Fatal(err)
		}
		return steps.Load() - before
	}
	// The end of indexing tidies up in the background, and may do so during one of
	// these. The least of three rounds is without it.
	save, create, remove = math.MaxInt64, math.MaxInt64, math.MaxInt64
	created := filepath.Join(dir, "new.nix")
	for range 3 {
		save = min(save, report("f3.nix"))
		if err := os.WriteFile(created, []byte("{ }"), 0o600); err != nil {
			t.Fatal(err)
		}
		create = min(create, report("new.nix"))
		if err := os.Remove(created); err != nil {
			t.Fatal(err)
		}
		remove = min(remove, report("new.nix"))
	}
	var names []string
	for i := range files / 2 {
		names = append(names, fmt.Sprintf("f%d.nix", i))
	}
	return save, create, remove, report(names...)
}

// checkEdits tests that an edit costs what changed, not what the workspace holds.
func checkEdits(t *testing.T, check func(name string, small, large int64)) {
	save, create, remove, burst := edits(t, size)
	save2, create2, remove2, burst2 := edits(t, 2*size)
	t.Logf("%d files: save %d, create %d, delete %d, burst %d; twice as many: %d, %d, %d, %d",
		size, save, create, remove, burst, save2, create2, remove2, burst2)
	if save2 > save+save/4+fewSteps {
		t.Errorf("a save took %d steps, and %d in a workspace twice the size", save, save2)
	}
	for name, more := range map[string]int64{"new": create2 - create, "deleted": remove2 - remove} {
		if more > size*maxPerFile {
			t.Errorf("a %s file took %d more steps with %d more files", name, more, size)
		}
	}
	check("workspace: burst", burst, burst2)
}
