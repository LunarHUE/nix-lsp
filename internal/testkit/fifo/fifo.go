//go:build !windows

// Package fifo makes named pipes for tests.
package fifo

import (
	"syscall"
	"testing"
)

// Make creates a named pipe at path. It skips the test on Windows, where a
// directory cannot hold one.
func Make(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}
