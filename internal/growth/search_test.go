package growth

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/server"
)

// maxPerSearched is how many steps a symbol search may take for a file that it
// does not read: one for its stamp and a few for its signature.
const maxPerSearched = 30

// searches counts the steps of three symbol searches in a workspace with that many
// files: for a name that no file has, for one that every file has, and for one
// more letter of a name that every file uses but only 20 bind.
func searches(t *testing.T, files int) (none, frequent, letter int64) {
	t.Helper()
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour) // a new file could still change unseen
	for i := range files {
		source := "{\n" + lines(20, "  attr# = { common = [ needle 2 3 ]; };\n")
		if i%(files/20) == 0 {
			source += "  needle = 1;\n"
		}
		path := filepath.Join(dir, fmt.Sprintf("f%d.nix", i))
		if err := os.WriteFile(path, []byte(source+"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	handler := openWorkspace(t, dir)
	defer handler.Close()
	search := func(query string, want int) int64 {
		// The least of three is without the work that ends in the background.
		least := int64(math.MaxInt64)
		for range 3 {
			before := steps.Load()
			answer, err := handler.Handle(context.Background(), lsp.MethodWorkspaceSymbol, json.RawMessage(fmt.Sprintf(`{"query":%q}`, query)))
			if err != nil {
				t.Fatal(err)
			}
			least = min(least, steps.Load()-before)
			if found := answer.([]server.SymbolInformation); len(found) != want {
				t.Fatalf("%q has %d symbols in %d files, want %d", query, len(found), files, want)
			}
		}
		return least
	}
	none, frequent = search("zzqqx", 0), search("common", 128)
	search("need", 20)
	return none, frequent, search("needl", 20)
}

// TestSearchGrowth checks that a symbol search reads only files that can match.
func TestSearchGrowth(t *testing.T) {
	if steps == nil {
		overlay, err := writeOverlay(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("go", "test", "-vet=off", "-count=1", "-v", "-overlay", overlay, "-run", "^TestSearchGrowth$", ".").CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	none, frequent, letter := searches(t, size)
	none2, frequent2, letter2 := searches(t, 2*size)
	t.Logf("%d files: no match %d, frequent word %d, next letter %d; twice as many: %d, %d, %d", size, none, frequent, letter, none2, frequent2, letter2)
	for name, more := range map[string]int64{"no match": none2 - none, "frequent word": frequent2 - frequent, "next letter": letter2 - letter} {
		if more > size*maxPerSearched {
			t.Errorf("%s: %d more steps with %d more files", name, more, size)
		}
	}
	if none > size*maxPerSearched {
		t.Errorf("no match: %d steps for %d files", none, size)
	}
}
