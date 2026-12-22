package nixcmd

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFind(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no Nix for Windows")
	}
	old := systemDirs
	t.Cleanup(func() { systemDirs = old })
	home, system, onPath := t.TempDir(), t.TempDir(), t.TempDir()
	systemDirs = []string{system}
	t.Setenv("HOME", home)
	t.Setenv("PATH", onPath)

	if path, err := Find(); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("got %q, %v without a nix", path, err)
	}
	if _, err := (Exec{}).Run(t.Context(), Command{Name: "nix", Dir: "/"}); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("Run without a nix: %v", err)
	}
	// Each of these comes before the ones above it.
	for _, dir := range []string{filepath.Join(home, ".local/state/nix/profile/bin"), filepath.Join(home, ".nix-profile/bin"), system, onPath} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, "nix")
		if err := os.WriteFile(want, []byte("#!/bin/sh\necho found\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if path, err := Find(); err != nil || path != want {
			t.Errorf("got %q, %v; want %q", path, err, want)
		}
	}
	if out, err := (Exec{}).Run(t.Context(), Command{Name: "nix", Dir: "/"}); err != nil || out != "found\n" {
		t.Errorf("Run: %q, %v", out, err)
	}
}
