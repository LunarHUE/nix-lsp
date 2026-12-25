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
	ignored   []string // directories under Root that git ignores, spelled like it, sorted
	// unsure has the last element of each of links and ignored. What is there can
	// change without a word.
	unsure   map[string]bool
	repo     repo
	patterns patterns // empty while nothing depends on them
}

// Rel returns path relative to the root, with forward slashes. It accepts both
// the client's spelling of the root and the resolved one.
func (s *State) Rel(path string) (string, bool) {
	if rel, ok := relTo(s.Root, path); ok {
		return rel, true
	}
	return relTo(s.realRoot, path)
}

// HasGit reports whether the workspace is in a git repository that could be read.
func (s *State) HasGit() bool { return s.repo.tracked != nil }

func (s *State) hasFile(path string) bool { return contains(s.Files, path) }

func contains(sorted []string, path string) bool {
	_, found := slices.BinarySearch(sorted, path)
	return found
}

func (s *State) setUnsure(links, ignored []string) {
	slices.Sort(links)
	slices.Sort(ignored)
	s.links, s.ignored, s.unsure = links, ignored, make(map[string]bool, len(links)+len(ignored))
	for _, path := range slices.Concat(links, ignored) {
		s.unsure[filepath.Base(path)] = true
	}
}

// inIgnored reports whether path is in one of the ignored directories.
func (s *State) inIgnored(path string) bool {
	if len(s.ignored) == 0 {
		return false
	}
	rel, ok := s.Rel(path)
	return ok && isBelow(s.ignored, filepath.Join(s.Root, filepath.FromSlash(rel)))
}

// isBelow reports whether path is in one of the sorted directories.
func isBelow(sorted []string, path string) bool {
	for dir := filepath.Dir(path); len(dir) < len(path); path, dir = dir, filepath.Dir(dir) {
		if contains(sorted, dir) {
			return true
		}
	}
	return false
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
	s.repo = readRepo(ctx, s.realRoot)
	ignorer := newIgnorer(ctx, s.repo, s.realRoot)
	defer ignorer.close()
	found, err := crawl(ctx, root, s.realRoot, ignorer)
	if ignorer != nil {
		s.patterns = ignorer.patterns
		if err == nil && ignorer.err != nil {
			found, err = crawl(ctx, root, s.realRoot, nil)
		}
	}
	if err != nil {
		return nil, err
	}
	s.Files = found.files
	s.setUnsure(found.links, found.ignored)
	s.flakeDirs = s.nestedDirs(s.Files)
	s.readNested(nil, nil)
	s.repo.share(s.realRoot, root, s.Files)
	return s, ctx.Err()
}

// changed reports whether a cheap look at the root, the index and the ignore patterns
// finds anything that discover would now read differently.
func (s *State) changed(start string) bool {
	if start == "" {
		return s.Root != ""
	}
	root, err := DetectRoot(start)
	return err != nil || root != s.Root || hasFlake(root) != s.HasFlake ||
		!bytes.Equal(readLock(root), s.Lock) || s.nestedChanged() || s.repo.changed(s.realRoot) || s.patterns.racy || s.patterns.changed()
}

func hasFlake(root string) bool {
	return fileExists(filepath.Join(root, "flake.nix"))
}

func readLock(root string) []byte {
	lock, _ := vfs.ReadRegular(filepath.Join(root, "flake.lock"))
	return lock
}

// found is what crawl lists.
type found struct{ files, links, ignored []string }

// crawl lists the Nix files, the symlinks and the ignored directories below
// realRoot, spelled with root in its place. Entries it cannot read, and names that do
// not lead to a regular file, are left out of files. So is all of a linked worktree.
func crawl(ctx context.Context, root, realRoot string, ignorer *ignorer) (found, error) {
	out := found{files: []string{}}
	spell := func(path string) string { return filepath.Join(root, strings.TrimPrefix(path, realRoot)) }
	err := filepath.WalkDir(realRoot, func(path string, entry os.DirEntry, err error) error {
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
			if path == realRoot {
				return nil
			}
			if shouldSkipDir(entry.Name()) {
				return filepath.SkipDir
			}
			if ignorer.ignored(path) {
				out.ignored = append(out.ignored, spell(path))
				return filepath.SkipDir
			}
			return nil
		}
		if dir := filepath.Dir(path); entry.Name() == ".git" && dir != realRoot && isWorktree(dir) {
			// The names before .git have been visited already.
			below := spell(dir) + string(filepath.Separator)
			inside := func(file string) bool { return strings.HasPrefix(file, below) }
			for _, list := range []*[]string{&out.files, &out.links, &out.ignored} {
				*list = slices.DeleteFunc(*list, inside)
			}
			return filepath.SkipDir // the rest of dir
		}
		isLink := entry.Type()&os.ModeSymlink != 0
		if !isLink && filepath.Ext(path) != ".nix" {
			return nil
		}
		spelled := spell(path)
		if isLink {
			out.links = append(out.links, spelled)
			if filepath.Ext(path) != ".nix" {
				return nil
			}
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				return nil
			}
		} else if !entry.Type().IsRegular() {
			return nil
		}
		out.files = append(out.files, spelled)
		return nil
	})
	if err != nil {
		return found{}, err
	}
	slices.Sort(out.files)
	pack(out.files)
	return out, nil
}
