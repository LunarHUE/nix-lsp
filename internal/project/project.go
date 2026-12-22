// Package project discovers Nix workspace roots and files.
package project

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

// File describes a discovered Nix source file.
type File struct {
	// Path is the normalized absolute filesystem path.
	Path string
	// URI is the file:// URI for Path.
	URI string
	// GitTracked reports whether git lists this file as tracked.
	GitTracked bool
}

// Workspace describes a discovered project root and its Nix files.
type Workspace struct {
	// Root is the normalized absolute workspace root path.
	Root string
	// RootURI is the file:// URI for Root.
	RootURI string
	// HasFlake reports whether Root contains flake.nix.
	HasFlake bool
	// HasGit reports whether Root is inside a git checkout.
	HasGit bool
	// Files is the deterministic list of Nix files under Root.
	Files []File
}

// Discover finds the workspace root for start and crawls Nix files below it.
func Discover(start string) (Workspace, error) {
	state, err := discover(context.Background(), start)
	if err != nil {
		return Workspace{}, err
	}
	rootURI, err := PathToURI(state.Root)
	if err != nil {
		return Workspace{}, err
	}
	prober := newProber(state)
	files := make([]File, 0, len(state.Files))
	for _, path := range state.Files {
		uri, err := PathToURI(path)
		if err != nil {
			return Workspace{}, err
		}
		files = append(files, File{Path: path, URI: uri, GitTracked: prober.status(path) == imports.Tracked})
	}
	return Workspace{
		Root:     state.Root,
		RootURI:  rootURI,
		HasFlake: state.HasFlake,
		HasGit:   state.repo.tracked != nil,
		Files:    files,
	}, nil
}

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

// NormalizePath returns a cleaned absolute filesystem path.
func NormalizePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("project: empty path")
	}
	if strings.HasPrefix(path, "file://") {
		return URIToPath(path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

// PathToURI converts a local filesystem path to a file:// URI.
func PathToURI(path string) (string, error) {
	normalized, err := NormalizePath(path)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(normalized)}
	if runtime.GOOS == "windows" && !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	return u.String(), nil
}

// URIToPath converts a file:// URI to a local filesystem path.
func URIToPath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("project: unsupported URI scheme %q", u.Scheme)
	}
	if u.Host != "" && u.Host != "localhost" {
		return "", fmt.Errorf("project: unsupported file URI host %q", u.Host)
	}
	if u.Path == "" {
		return "", errors.New("project: empty file URI path")
	}

	path := filepath.FromSlash(u.Path)
	if runtime.GOOS == "windows" {
		path = strings.TrimPrefix(path, string(filepath.Separator))
	}
	return NormalizePath(path)
}

func normalizeStartDir(start string) (string, error) {
	normalized, err := NormalizePath(start)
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
	case ".git", ".hg", ".svn", ".direnv", ".cache", "node_modules", "result":
		return true
	}
	return strings.HasPrefix(name, "result-")
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
