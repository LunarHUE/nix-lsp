package project

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// State is one reading of a workspace's files and git index. It is immutable.
type State struct {
	// Root is the workspace directory as the client spells it, "" when the
	// session has no folder.
	Root string
	// HasFlake reports whether Root contains flake.nix.
	HasFlake bool
	// Files lists the Nix files under Root, sorted and spelled like Root.
	Files []string
	// Lock is the content of Root's flake.lock, nil when it cannot be read.
	Lock []byte
	// Nested lists the flakes below Root that have a flake.lock, sorted by Dir.
	Nested []Flake

	flakeDirs []string // directories below Root with a flake.nix
	realRoot  string   // Root with symlinks resolved
	links     []string // symlinks under Root, spelled like it, sorted; may list some that are gone
	// linkNames has the last element of each of links.
	linkNames map[string]bool
	repo      repo
}

// Rel returns path relative to the root, with forward slashes. It accepts both
// the client's spelling of the root and the resolved one.
func (s *State) Rel(path string) (string, bool) {
	if rel, ok := relTo(s.Root, path); ok {
		return rel, true
	}
	return relTo(s.realRoot, path)
}

func (s *State) hasFile(path string) bool { return contains(s.Files, path) }

func contains(sorted []string, path string) bool {
	_, found := slices.BinarySearch(sorted, path)
	return found
}

func (s *State) setLinks(links []string) {
	slices.Sort(links)
	s.links, s.linkNames = links, make(map[string]bool, len(links))
	for _, link := range links {
		s.linkNames[filepath.Base(link)] = true
	}
}

// discover reads the workspace that contains start.
func discover(ctx context.Context, start string) (*State, error) {
	if start == "" {
		return &State{}, nil
	}
	root, err := DetectRoot(start)
	if err != nil {
		return nil, err
	}
	s := &State{Root: root, HasFlake: hasFlake(root), Lock: readLock(root)}
	if s.realRoot, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	files, links, err := crawl(ctx, root, s.realRoot)
	if err != nil {
		return nil, err
	}
	s.Files = files
	s.setLinks(links)
	s.flakeDirs = s.nestedDirs(files)
	s.readNested(nil, nil)
	s.repo = readRepo(ctx, s.realRoot, root, files)
	return s, ctx.Err()
}

// changed reports whether a cheap look at the root and the index finds anything
// that discover would now read differently.
func (s *State) changed(start string) bool {
	if start == "" {
		return s.Root != ""
	}
	root, err := DetectRoot(start)
	return err != nil || root != s.Root || hasFlake(root) != s.HasFlake ||
		!bytes.Equal(readLock(root), s.Lock) || s.nestedChanged() || s.repo.changed(s.realRoot)
}

func hasFlake(root string) bool {
	return fileExists(filepath.Join(root, "flake.nix"))
}

func readLock(root string) []byte {
	lock, _ := vfs.ReadRegular(filepath.Join(root, "flake.lock"))
	return lock
}

// crawl lists the Nix files and the symlinks below realRoot, spelled with root in
// its place. Entries it cannot read, and names that do not lead to a regular file,
// are left out of files. So is all of a linked worktree.
func crawl(ctx context.Context, root, realRoot string) (files, links []string, err error) {
	files = []string{}
	err = filepath.WalkDir(realRoot, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == realRoot {
				return err
			}
			return nil
		}
		if entry.IsDir() {
			if path != realRoot && shouldSkipDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if dir := filepath.Dir(path); entry.Name() == ".git" && dir != realRoot && isWorktree(dir) {
			// The names before .git have been visited already.
			below := filepath.Join(root, strings.TrimPrefix(dir, realRoot)) + string(filepath.Separator)
			inside := func(file string) bool { return strings.HasPrefix(file, below) }
			files, links = slices.DeleteFunc(files, inside), slices.DeleteFunc(links, inside)
			return filepath.SkipDir // the rest of dir
		}
		isLink := entry.Type()&os.ModeSymlink != 0
		if !isLink && filepath.Ext(path) != ".nix" {
			return nil
		}
		rel, err := filepath.Rel(realRoot, path)
		if err != nil {
			return err
		}
		spelled := filepath.Join(root, rel)
		if isLink {
			links = append(links, spelled)
			if filepath.Ext(path) != ".nix" {
				return nil
			}
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				return nil
			}
		} else if !entry.Type().IsRegular() {
			return nil
		}
		files = append(files, spelled)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(files)
	pack(files)
	return files, links, nil
}
