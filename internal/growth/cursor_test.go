package growth

import (
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fixes"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The steps that a line of the test file may take. To lex it takes 850 and to check it
// for the diagnostics 1160.
const (
	maxUnusedPerLine  = 400
	maxActionsPerLine = 1000
)

// TestCleanCursor checks what an editor pays for each cursor move over code that
// nothing is wrong with. No fix applies there, so neither the tokens of the file nor
// its diagnostics are needed.
func TestCleanCursor(t *testing.T) {
	if !counting(t, 2*time.Minute) {
		return
	}
	in := newInput(t, "{ call }:\nlet\n  own = 1;\nin\n{\n"+lines(size, "  name# = call ./x.nix { a = own; b = [ 1 2 3 ]; };\n")+"}\n")
	count := func(run func()) int64 {
		run()
		before := steps.Load()
		run()
		return steps.Load() - before
	}
	unused := count(func() {
		if found := fixes.Unused(in.scopes, in.tree, syntax.Range{Start: in.middle, End: in.middle}); len(found) > 0 {
			t.Fatalf("got %v in clean code", found)
		}
	})
	request := count(func() { request(lsp.MethodTextDocumentCodeAction)(in) })
	t.Logf("%d lines: unused fixes %d, code actions %d", size, unused, request)
	if limit := int64(size * maxUnusedPerLine); unused > limit {
		t.Errorf("the unused fixes took %d steps, want at most %d", unused, limit)
	}
	if limit := int64(size * maxActionsPerLine); request > limit {
		t.Errorf("the code actions took %d steps, want at most %d", request, limit)
	}
}
