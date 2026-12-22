package project

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// flakes.go says which flake a file belongs to. A repository can hold several,
// each with its own lock.

// Flake is a directory with a flake.nix, and its flake.lock.
type Flake struct {
	// Dir is relative to the root, with forward slashes. It is "." for the root.
	Dir string
	// Lock is the content of flake.lock, nil when it cannot be read.
	Lock []byte

	stamp stamp
}

// Equal reports whether both are the same directory with the same lock.
func (f Flake) Equal(other Flake) bool {
	return f.Dir == other.Dir && bytes.Equal(f.Lock, other.Lock)
}

// stamp tells a written file from the one read before without reading it.
type stamp struct {
	size    int64
	written time.Time
}

// FlakeOf returns the flake that decides which nixpkgs the file at path uses: the
// nearest one at or above it that has a lock, else the root's, with or without one.
func (s *State) FlakeOf(path string) Flake {
	best := Flake{Dir: ".", Lock: s.Lock}
	if len(s.Nested) == 0 {
		return best
	}
	rel, ok := s.Rel(path)
	if !ok {
		return best
	}
	for _, f := range s.Nested {
		// A directory sorts before those in it, so the last match is the nearest.
		if below, ok := strings.CutPrefix(rel, f.Dir); ok && strings.HasPrefix(below, "/") {
			best = f
		}
	}
	return best
}

// InNestedFlake answers from the disk whether path is in a flake with a lock below
// root. It is for the time before the first State.
func InNestedFlake(root, path string) bool {
	rel, ok := relTo(root, path)
	if !ok {
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return false
		}
		if rel, ok = relTo(real, path); !ok {
			return false
		}
	}
	for dir := filepath.Dir(filepath.FromSlash(rel)); dir != "."; dir = filepath.Dir(dir) {
		at := filepath.Join(root, dir)
		if fileExists(filepath.Join(at, "flake.nix")) && fileExists(filepath.Join(at, "flake.lock")) {
			return true
		}
	}
	return false
}

// IsFlake reports whether file is the flake.nix of the root or of a directory in it.
func (s *State) IsFlake(file string) bool {
	rel, ok := s.Rel(file)
	return ok && path.Base(rel) == "flake.nix"
}

// OwnsLock reports whether file is the flake.nix of the flake that FlakeOf returns,
// so that the lock is its own. The root's flake.nix needs no lock for that.
func (s *State) OwnsLock(file string) bool {
	rel, ok := s.Rel(file)
	return ok && rel == path.Join(s.FlakeOf(file).Dir, "flake.nix")
}

// FilesIn returns the part of Files that is in dir, a Flake.Dir, or deeper.
func (s *State) FilesIn(dir string) []string {
	if dir == "." {
		return s.Files
	}
	return filesBelow(s.Files, filepath.Join(s.Root, filepath.FromSlash(dir)))
}

// nestedDirs lists the directories below the root that have a flake.nix in files.
func (s *State) nestedDirs(files []string) (dirs []string) {
	for _, file := range files {
		if !strings.HasSuffix(file, "flake.nix") || filepath.Base(file) != "flake.nix" {
			continue
		}
		if dir := filepath.Dir(file); dir != s.Root {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// readNested sets Nested from the locks on disk. It takes those of old that look the
// same, unless their path was touched: a file can be written twice within one tick of
// its clock.
func (s *State) readNested(old []Flake, touched map[string]bool) {
	if len(s.flakeDirs) == 0 {
		s.Nested = nil
		return
	}
	known := make(map[string]Flake, len(old))
	for _, f := range old {
		known[f.Dir] = f
	}
	var nested []Flake
	for _, dir := range s.flakeDirs {
		rel, ok := s.Rel(dir)
		if !ok {
			continue
		}
		lock := filepath.Join(dir, "flake.lock")
		now, ok := stampOf(lock)
		if !ok {
			continue
		}
		f, have := known[rel]
		if !have || f.stamp != now || touched[lock] {
			content, err := vfs.ReadRegular(lock)
			if err != nil {
				continue
			}
			if !have || !bytes.Equal(f.Lock, content) {
				f = Flake{Dir: rel, Lock: content}
			}
			f.stamp = now
		}
		nested = append(nested, f)
	}
	slices.SortFunc(nested, func(a, b Flake) int { return strings.Compare(a.Dir, b.Dir) })
	s.Nested = nested
}

func stampOf(lock string) (stamp, bool) {
	info, err := os.Stat(lock)
	if err != nil || !info.Mode().IsRegular() {
		return stamp{}, false
	}
	return stamp{info.Size(), info.ModTime()}, true
}

// nestedChanged is a cheap look for a nested lock that came, went or was written.
func (s *State) nestedChanged() bool {
	at := 0
	known := make(map[string]stamp, len(s.Nested))
	for _, f := range s.Nested {
		known[f.Dir] = f.stamp
	}
	for _, dir := range s.flakeDirs {
		now, ok := stampOf(filepath.Join(dir, "flake.lock"))
		if !ok {
			continue
		}
		at++
		rel, _ := s.Rel(dir)
		if was, ok := known[rel]; !ok || was != now {
			return true
		}
	}
	return at != len(known)
}

// changedFlakes lists the directories of the nested flakes that only one of the two
// has, or that have another lock.
func changedFlakes(old, next []Flake) (dirs []string) {
	missing := func(from, in []Flake) {
		for _, f := range from {
			if !slices.ContainsFunc(in, f.Equal) && !slices.Contains(dirs, f.Dir) {
				dirs = append(dirs, f.Dir)
			}
		}
	}
	missing(old, next)
	missing(next, old)
	return dirs
}
