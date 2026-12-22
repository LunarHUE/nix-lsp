package vfs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/testkit/fifo"
)

func TestFIFORejected(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe.nix")
	fifo.Make(t, pipe)
	done := make(chan error, 1)
	go func() {
		_, err := New().Snapshot().ReadFile(pipe)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("ReadFile(fifo) error = nil")
		}
	case <-time.After(5 * time.Second):
		// Release the blocked reader so the failure does not leak it.
		if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		t.Fatal("ReadFile(fifo) blocked")
	}
}

func TestHugeFileRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "huge.nix")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 65<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := New().Snapshot().ReadFile(path); err == nil {
		t.Fatal("ReadFile() of a 65 MiB file error = nil")
	}
}
