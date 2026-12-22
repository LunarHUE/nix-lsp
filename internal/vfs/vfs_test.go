package vfs

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestURIConversionRoundTrips(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "with space.nix")

	uri, err := PathToURI(path)
	if err != nil {
		t.Fatalf("PathToURI() error = %v", err)
	}
	if !strings.HasPrefix(uri, "file://") {
		t.Fatalf("PathToURI() = %q, want file:// prefix", uri)
	}
	if strings.Contains(uri, " ") {
		t.Fatalf("PathToURI() = %q, want escaped spaces", uri)
	}

	roundTrip, err := URIToPath(uri)
	if err != nil {
		t.Fatalf("URIToPath() error = %v", err)
	}
	normalized, err := NormalizePath(path)
	if err != nil {
		t.Fatalf("NormalizePath() error = %v", err)
	}
	if roundTrip != normalized {
		t.Fatalf("URIToPath(PathToURI(path)) = %q, want %q", roundTrip, normalized)
	}
}

func TestURIRejectsUnsupportedSchemes(t *testing.T) {
	if _, err := URIToPath("https://example.com/file.nix"); err == nil {
		t.Fatal("URIToPath() error = nil, want unsupported scheme error")
	}
}
