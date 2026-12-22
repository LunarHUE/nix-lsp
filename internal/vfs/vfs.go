// Package vfs reads files and converts between paths and file URIs.
package vfs

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// NormalizePath returns a cleaned absolute filesystem path.
func NormalizePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("vfs: empty path")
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
		return "", fmt.Errorf("vfs: unsupported URI scheme %q", u.Scheme)
	}
	if u.Host != "" && u.Host != "localhost" {
		return "", fmt.Errorf("vfs: unsupported file URI host %q", u.Host)
	}
	if u.Path == "" {
		return "", errors.New("vfs: empty file URI path")
	}

	path := filepath.FromSlash(u.Path)
	if runtime.GOOS == "windows" {
		path = strings.TrimPrefix(path, string(filepath.Separator))
	}
	return NormalizePath(path)
}
