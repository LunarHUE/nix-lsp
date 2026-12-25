package project

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func textNames(t *testing.T, state *State, most int) string {
	t.Helper()
	var names []string
	for file := range state.textFiles(context.Background(), func(name string) bool { return strings.HasSuffix(name, ".sh") }, most) {
		if rel, ok := relTo(state.Root, file.Path); !ok || !strings.HasSuffix(file.Name, rel) {
			t.Errorf("%s is at %s", file.Name, file.Path)
		}
		names = append(names, file.Name)
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func TestTextFiles(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", ".gitignore", "out\n", "a.sh", "", "b.md", "", "sub/c.sh", "", "sub/d é.sh", "", "node_modules/x.sh", "")
	tree(t, root, "new.sh", "", "out/ignored.sh", "", "sub/new.sh", "", ".worktrees/w/x.sh", "", ".worktrees/w/.git", "gitdir: /r/.git/worktrees/w")
	for _, tc := range []struct {
		start string
		most  int
		want  string
	}{
		{root, 100, "a.sh new.sh sub/c.sh sub/d é.sh sub/new.sh"},
		{root, 3, "a.sh sub/c.sh sub/d é.sh"},
	} {
		state := discoverForTest(t, tc.start)
		if got := textNames(t, state, tc.most); got != tc.want {
			t.Errorf("at most %d: %s, want %s", tc.most, got, tc.want)
		}
		if dir, ok := state.TopDir("sub"); !ok || dir != filepath.Join(state.Root, "sub") {
			t.Errorf("sub is %s %v", dir, ok)
		}
		if _, ok := state.TopDir("a.sh"); ok {
			t.Error("a.sh is a directory")
		}
		if _, ok := state.TopDir(".."); ok {
			t.Error("the directory above is part of the workspace")
		}
	}
}

func TestTextFilesWithoutGit(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.sh", "", "sub/c.sh", "", "node_modules/x.sh", "", "w/x.sh", "", "w/.git", "gitdir: /r/.git/worktrees/w")
	if got, want := textNames(t, discoverForTest(t, root), 100), "a.sh sub/c.sh"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
}

// A workspace that is a link, or below the top of the repository, keeps its own paths.
func TestTextFilesBelowTop(t *testing.T) {
	root := repoFixture(t, "x.sh", "", "sub/flake.nix", "{}", "sub/c.sh", "")
	state := discoverForTest(t, root)
	if got, want := textNames(t, state, 100), "sub/c.sh x.sh"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if runtime.GOOS == "windows" {
		return // a link needs a permission
	}
	link := filepath.Join(t.TempDir(), "link")
	symlink(t, root, link)
	if got, want := textNames(t, discoverForTest(t, link), 100), "sub/c.sh x.sh"; got != want {
		t.Errorf("through a link: %s, want %s", got, want)
	}
}

func TestTextFilesStop(t *testing.T) {
	files := []string{"flake.nix", "{}", "a.sh", "", "b.sh", ""}
	for _, root := range []string{repoFixture(t, files...), tree(t, t.TempDir(), files...)} {
		state := discoverForTest(t, root)
		all := func(string) bool { return true }
		n := 0
		for range state.TextFiles(context.Background(), all) {
			n++
			break
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for range state.TextFiles(ctx, all) {
			n++
		}
		if n != 1 {
			t.Errorf("got %d files, want 1", n)
		}
	}
}
