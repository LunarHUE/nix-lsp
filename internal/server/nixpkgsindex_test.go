package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestIndexNixpkgs measures the first pass over a checkout of nixpkgs under
// $NIXLS_CORPUS/repos. The limits are several times what it takes, so only a
// change of kind fails. Run it alone: the peak is that of the whole process.
func TestIndexNixpkgs(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	root := filepath.Join(corpus, "repos", "NixOS__nixpkgs")
	if _, err := os.Stat(root); err != nil {
		t.Skip("the corpus has no nixpkgs")
	}
	const (
		maxTime   = 10 * time.Minute
		maxMemory = 2 << 30
	)
	handler := newTestHandler()
	defer handler.Close()
	start := time.Now()
	send(t, handler, "initialize", map[string]any{
		"rootUri":               mustURI(t, root),
		"initializationOptions": map[string]any{"optionsPath": "off", "packagesPath": "off"},
	})
	ctx, cancel := context.WithTimeout(t.Context(), maxTime)
	defer cancel()
	if err := handler.WaitIdle(ctx); err != nil {
		t.Fatalf("not indexed after %v: %v", maxTime, err)
	}
	files, memory := len(handler.session.Snapshot().Disk.Files), peakRSS()
	// nightly.yml reads this line.
	t.Logf("indexed %d files in %d s, peak memory %d MB", files, int(time.Since(start).Seconds()), memory>>20)
	if files < 20_000 {
		t.Errorf("found only %d files", files)
	}
	if memory > maxMemory {
		t.Errorf("used %d MB, want at most %d MB", memory>>20, maxMemory>>20)
	}
}
