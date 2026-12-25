package project

import (
	"context"
	"io/fs"
	"iter"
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

// TextFiles goes through the files of the workspace whose Name wanted accepts, without
// those that git ignores. It asks git now, and s keeps nothing of the answer. A very
// large repository gives only the files that git tracks. The sequence ends early when
// ctx is done, so check that afterwards.
func (s *State) TextFiles(ctx context.Context, wanted func(name string) bool) iter.Seq[TextFile] {
	return s.textFiles(ctx, wanted, maxListed)
}

func (s *State) textFiles(ctx context.Context, wanted func(name string) bool, most int) iter.Seq[TextFile] {
	return func(yield func(TextFile) bool) {
		if s.Root == "" {
			return
		}
		if s.repo.tracked == nil {
			s.walkTexts(ctx, wanted, yield)
			return
		}
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		// The caller can read the tracked files while git looks for the others.
		others := make(chan string, 1)
		if len(s.repo.tracked) <= most {
			go func() {
				// Without the untracked files, the answer still has most of the uses.
				out, _ := git(ctx, s.realRoot, "ls-files", "-z", "--others", "--exclude-standard", "--full-name")
				others <- out
			}()
		} else {
			others <- ""
		}
		give := func(name string) bool {
			if !wanted(name) || strings.HasSuffix(name, "/") {
				return true
			}
			rel, ok := relTo(s.realRoot, filepath.Join(s.repo.top, filepath.FromSlash(name)))
			if !ok || s.skipped(rel) {
				return true
			}
			return yield(TextFile{name, filepath.Join(s.Root, filepath.FromSlash(rel))})
		}
		for _, name := range s.repo.tracked {
			if ctx.Err() != nil || !give(name) {
				return
			}
		}
		for name := range strings.SplitSeq(<-others, "\x00") {
			if ctx.Err() != nil || !give(name) {
				return
			}
		}
	}
}

// skipped reports whether rel is in a directory that no search of the workspace enters.
func (s *State) skipped(rel string) bool {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	return dir != "." && slices.ContainsFunc(strings.Split(dir, "/"), shouldSkipDir)
}

func (s *State) walkTexts(ctx context.Context, wanted func(name string) bool, yield func(TextFile) bool) {
	seen := 0
	_ = filepath.WalkDir(s.Root, func(path string, entry fs.DirEntry, err error) error {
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
		if rel, ok := relTo(s.Root, path); ok && entry.Type().IsRegular() && wanted(rel) && !yield(TextFile{rel, path}) {
			return filepath.SkipAll
		}
		return nil
	})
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
