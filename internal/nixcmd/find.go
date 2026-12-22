package nixcmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// ErrNotInstalled means that there is no nix on this machine that Find finds.
var ErrNotInstalled = errors.New("Nix is not installed, or nixls cannot find it")

// systemDirs are where an installed nix is, for every user.
var systemDirs = []string{"/run/current-system/sw/bin", "/nix/var/nix/profiles/default/bin"}

// Find returns the path of nix: the one on the PATH, or else the one in a place
// where installers put it. An editor that was open during the installation, or
// that macOS started from the Dock, does not have those on its PATH.
func Find() (string, error) {
	path, err := exec.LookPath("nix")
	if !errors.Is(err, exec.ErrNotFound) {
		return path, err
	}
	if runtime.GOOS == "windows" {
		return "", ErrNotInstalled
	}
	dirs := systemDirs
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		dirs = append(dirs[:len(dirs):len(dirs)],
			filepath.Join(home, ".nix-profile/bin"), filepath.Join(home, ".local/state/nix/profile/bin"))
	}
	for _, dir := range dirs {
		if path, err := exec.LookPath(filepath.Join(dir, "nix")); err == nil {
			return path, nil
		}
	}
	return "", ErrNotInstalled
}
