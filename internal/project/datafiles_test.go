package project

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestTrackFiles(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "", "a.nix", "", "b.nix", "", "pin.json", "{}")
	a, b, pin, gone := filepath.Join(root, "a.nix"), filepath.Join(root, "b.nix"), filepath.Join(root, "pin.json"), filepath.Join(root, "gone.json")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(pin, old, old); err != nil {
		t.Fatal(err)
	}
	var affected []string
	keeper := startKeeper(t, root, func(c Change) { affected = append(affected, c.Affected...) })
	look := func(step string, want ...string) {
		t.Helper()
		affected = nil
		keeper.CheckFiles()
		waitIdle(t, keeper)
		slices.Sort(affected)
		if !slices.Equal(affected, want) {
			t.Errorf("%s: affected %q, want %q", step, affected, want)
		}
	}
	look("nothing is tracked")
	keeper.TrackFiles(a, map[string]string{pin: FileStamp(pin)})
	keeper.TrackFiles(b, map[string]string{gone: FileStamp(gone)})
	look("nothing changed")

	if err := os.WriteFile(pin, []byte("[]"), 0o644); err != nil { // the same size
		t.Fatal(err)
	}
	look("another content", a)
	keeper.TrackFiles(a, map[string]string{pin: ""})
	look("read while it was new", a)
	keeper.TrackFiles(a, map[string]string{})
	look("no longer read")

	if err := os.WriteFile(gone, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	look("a new file", b)

	other := filepath.Join(root, "other.nix")
	keeper.TrackFiles(other, map[string]string{pin: ""})
	look("read by a file that is gone", b)
}
