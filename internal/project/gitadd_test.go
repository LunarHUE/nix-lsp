package project

import (
	"context"
	"path/filepath"
	"testing"
)

func TestGitAddRejectsGlobAndDirectory(t *testing.T) {
	needGit(t)
	root := t.TempDir()
	tree(t, root, "a.nix", "{}", "sub/secret.nix", "{}", "d.nix/key.pem", "k", "[ab].nix", "{}")
	runGit(t, root, "init", "-q")
	for _, name := range []string{"*.nix", "d.nix", "gone.nix"} {
		if err := gitAdd(context.Background(), root, filepath.Join(root, name)); err == nil {
			t.Errorf("gitAdd(%s) error = nil", name)
		}
	}
	if got := stagedFiles(t, root); got != "" {
		t.Fatalf("staged %q, want nothing", got)
	}
	if err := gitAdd(context.Background(), root, filepath.Join(root, "[ab].nix")); err != nil {
		t.Fatal(err)
	}
	if got := stagedFiles(t, root); got != "[ab].nix" {
		t.Fatalf("staged %q, want only [ab].nix", got)
	}
}
