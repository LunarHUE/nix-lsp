// Package project discovers Nix workspace roots and files.
package project

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// DetectRoot returns the nearest directory at or above start that has a
// flake.nix or a .git, else start's normalized directory. A flake outside the
// repository holding start is not its flake.
func DetectRoot(start string) (string, error) {
	dir, err := normalizeStartDir(start)
	if err != nil {
		return "", err
	}
	if marker := nearest(dir, "flake.nix", ".git"); marker != "" {
		return filepath.Dir(marker), nil
	}
	return dir, nil
}

func normalizeStartDir(start string) (string, error) {
	normalized, err := vfs.NormalizePath(start)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(normalized)
	if err == nil && !info.IsDir() {
		return filepath.Dir(normalized), nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err != nil && filepath.Ext(filepath.Base(normalized)) != "" {
		return filepath.Dir(normalized), nil
	}
	return normalized, nil
}

// nearest returns the path of the first of names found at or above dir, or "".
func nearest(dir string, names ...string) string {
	for {
		for _, name := range names {
			path := filepath.Join(dir, name)
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func shouldSkipDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".direnv", ".cache", "node_modules", ".worktrees", "result":
		return true
	}
	return strings.HasPrefix(name, "result-")
}

// SkipsDir reports whether no directory called name is ever a part of a workspace.
func SkipsDir(name string) bool { return shouldSkipDir(name) }

// isWorktree reports whether dir is a linked worktree, which is one more checkout of
// a repository. Its files are copies, and some tools keep hundreds of worktrees
// inside the main one. A submodule has a .git file too, but it leads elsewhere.
func isWorktree(dir string) bool {
	content, err := vfs.ReadRegular(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir: ")
	return ok && path.Base(path.Dir(filepath.ToSlash(gitDir))) == "worktrees"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
