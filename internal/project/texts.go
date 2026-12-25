package project

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxTexts bounds the files that TextFiles looks at in a folder without git.
const maxTexts = 200_000

// maxListed is the number of tracked files up to which git also looks for untracked
// ones. In a repository like nixpkgs that takes longer than the whole search.
const maxListed = 20_000

// TextFile is a file that is not Nix code.
type TextFile struct {
	// Name is its path from the top of the repository, with forward slashes. Without
	// git the workspace is the top.
	Name string
	Path string // spelled like State.Root
}

// TextFiles lists the files of the workspace whose Name wanted accepts, without those
// that git ignores. It asks git now, and s keeps nothing of the answer. A very large
// repository gives only the files that git tracks.
func (s *State) TextFiles(ctx context.Context, wanted func(name string) bool) ([]TextFile, error) {
	return s.textFiles(ctx, wanted, maxListed)
}

func (s *State) textFiles(ctx context.Context, wanted func(name string) bool, most int) ([]TextFile, error) {
	if s.Root == "" {
		return nil, nil
	}
	if s.repo.tracked == nil {
		return s.walkTexts(ctx, wanted)
	}
	var files []TextFile
	add := func(name string) {
		if !wanted(name) || strings.HasSuffix(name, "/") {
			return
		}
		rel, ok := relTo(s.realRoot, filepath.Join(s.repo.top, filepath.FromSlash(name)))
		if !ok {
			return
		}
		path := filepath.Join(s.Root, filepath.FromSlash(rel))
		if !s.skipped(rel) {
			files = append(files, TextFile{name, path})
		}
	}
	for _, name := range s.repo.tracked {
		add(name)
	}
	if len(s.repo.tracked) <= most {
		// Without the untracked files, the answer still has most of the uses.
		if out, err := git(ctx, s.realRoot, "ls-files", "-z", "--others", "--exclude-standard", "--full-name"); err == nil {
			for name := range strings.SplitSeq(out, "\x00") {
				add(name)
			}
		}
	}
	slices.SortFunc(files, func(a, b TextFile) int { return strings.Compare(a.Path, b.Path) })
	return files, ctx.Err()
}

// skipped reports whether rel is in a directory that no search of the workspace enters.
func (s *State) skipped(rel string) bool {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	return dir != "." && slices.ContainsFunc(strings.Split(dir, "/"), shouldSkipDir)
}

func (s *State) walkTexts(ctx context.Context, wanted func(name string) bool) (files []TextFile, err error) {
	seen := 0
	err = filepath.WalkDir(s.Root, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil // one bad directory must not hide the others
		}
		if entry.IsDir() {
			if path != s.Root && (shouldSkipDir(entry.Name()) || isWorktree(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if seen++; seen > maxTexts {
			return filepath.SkipAll
		}
		if rel, ok := relTo(s.Root, path); ok && entry.Type().IsRegular() && wanted(rel) {
			files = append(files, TextFile{rel, path})
		}
		return nil
	})
	return files, err
}

// TopDir returns where a path from the top of the repository is, if it is a directory
// of the workspace.
func (s *State) TopDir(name string) (string, bool) {
	path := filepath.Join(s.Root, filepath.FromSlash(name))
	if s.repo.tracked != nil {
		rel, ok := relTo(s.realRoot, filepath.Join(s.repo.top, filepath.FromSlash(name)))
		if !ok {
			return "", false
		}
		path = filepath.Join(s.Root, filepath.FromSlash(rel))
	}
	info, err := os.Stat(path)
	return path, err == nil && info.IsDir()
}

// FlakeDirs lists the directories with a flake.nix.
func (s *State) FlakeDirs() []string {
	if !s.HasFlake {
		return s.flakeDirs
	}
	return append([]string{s.Root}, s.flakeDirs...)
}
