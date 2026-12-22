package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A panic in one refresh must not take the server down or stop later ones.
func TestKeeperSurvivesPanic(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.nix")
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	keeper := newKeeper(func(Change) {
		if calls++; calls == 1 {
			panic("first change")
		}
	}, time.Hour)
	defer keeper.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keeper.Start(root)
	if err := keeper.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	keeper.Touch(path)
	if err := keeper.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	keeper.Close()
	if calls != 2 {
		t.Fatalf("%d changes, want 2", calls)
	}
}
