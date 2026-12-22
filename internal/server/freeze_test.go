package server

import (
	"context"
	"path/filepath"
	"testing"
)

// TestDidChangeBurstConvergesToLatestContent drives the user's scenario: a burst
// of keystroke didChanges that pass through many broken syntax states and end on
// valid content. The session must converge to the final buffer's diagnostics
// (empty), never leaving a stale syntax error stuck on screen.
func TestDidChangeBurstConvergesToLatestContent(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)
	openDocument(t, handler, uri, "{ ok = true; }")

	// 60 edits alternating broken/valid, ending clean.
	for i := range 60 {
		text := "{ ok = true; }"
		if i%2 == 0 {
			text = "{ ok = " // broken: unterminated
		}
		if _, err := handler.Handle(context.Background(), "textDocument/didChange", mustJSON(t, map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": i + 2},
			"contentChanges": []map[string]any{{"text": text}},
		})); err != nil {
			t.Fatalf("didChange %d error = %v", i, err)
		}
	}

	if got := waitForDiagnostics(t, handler, uri, 0); len(got) != 0 {
		t.Fatalf("final diagnostics = %+v, want none (converged to valid buffer)", got)
	}
}
