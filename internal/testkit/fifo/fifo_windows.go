// Package fifo makes named pipes for tests.
package fifo

import "testing"

// Make creates a named pipe at path. It skips the test on Windows, where a
// directory cannot hold one.
func Make(t *testing.T, path string) {
	t.Skip("no named pipes in a directory on Windows")
}
