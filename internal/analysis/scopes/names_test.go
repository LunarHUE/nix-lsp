package scopes

import (
	"runtime"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The names in a File point into its source. Copies of them took a quarter of the
// memory of a large file.
func TestNamesAreNotCopied(t *testing.T) {
	name := strings.Repeat("n", 64<<10)
	tree, err := syntax.Parse([]byte(name + ": { a." + name + " = [ " + name + " " + name + " ]; }"))
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	file := Analyze(tree)
	runtime.ReadMemStats(&after)
	if len(file.References) != 2 || file.References[0].Name != name || file.Bindings[1].AttrPath != "a."+name {
		t.Fatalf("got %d references, %d bindings", len(file.References), len(file.Bindings))
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > uint64(len(name)) {
		t.Errorf("Analyze allocated %d bytes for 4 uses of a name of %d", got, len(name))
	}
}
