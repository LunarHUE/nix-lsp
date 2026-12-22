package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/testkit/fifo"
)

func discoverForTest(t *testing.T, start string) *State {
	t.Helper()
	state, err := discover(context.Background(), start)
	if err != nil {
		t.Fatalf("discover(%s) error = %v", start, err)
	}
	return state
}

func tracked(state *State, path string) bool {
	return newProber(state).status(path) == imports.Tracked
}

func TestSymlinkRootIndexes(t *testing.T) {
	needGit(t)
	base := t.TempDir()
	real := tree(t, filepath.Join(base, "real"), "flake.nix", "{}", "lib.nix", "{}")
	runGit(t, real, "init", "-q")
	runGit(t, real, "add", ".")
	link := filepath.Join(base, "link")
	symlink(t, "real", link)

	state := discoverForTest(t, link)
	if state.Root != link || len(state.Files) != 2 {
		t.Fatalf("root = %s with %d files, want %s with 2", state.Root, len(state.Files), link)
	}
	if !tracked(state, filepath.Join(link, "lib.nix")) {
		t.Fatal("lib.nix under the opened spelling is not tracked")
	}
}

func TestUnreadableDirSkipped(t *testing.T) {
	needNonRoot(t)
	root := t.TempDir()
	tree(t, root, "flake.nix", "{}", "pgdata/x.nix", "{}", "z.nix", "{}")
	chmod(t, filepath.Join(root, "pgdata"), 0)
	if files := discoverForTest(t, root).Files; len(files) != 2 {
		t.Fatalf("files = %v, want flake.nix and z.nix", files)
	}
}

func TestNonASCIITracked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow this file name")
	}
	needGit(t)
	root := t.TempDir()
	tree(t, root, "módulos/lib.nix", "{}", "a\nb.nix", "{}")
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	state := discoverForTest(t, root)
	for _, name := range []string{"módulos/lib.nix", "a\nb.nix"} {
		if !tracked(state, filepath.Join(root, name)) {
			t.Errorf("%q is not tracked", name)
		}
	}
}

// A repository whose index cannot be read says nothing about what is tracked.
func TestCorruptIndexUnknown(t *testing.T) {
	needGit(t)
	root := t.TempDir()
	tree(t, root, "flake.nix", "{}")
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	writeFile(t, filepath.Join(root, ".git", "index"), "DIRC junk junk junk junk junk junk")
	if discoverForTest(t, root).repo.tracked != nil {
		t.Fatal("files are tracked with an unreadable index")
	}
}

func TestInheritedGitDirIgnored(t *testing.T) {
	needGit(t)
	base := t.TempDir()
	root, other := filepath.Join(base, "root"), filepath.Join(base, "other")
	tree(t, root, "lib.nix", "{}")
	tree(t, other, "x.nix", "{}")
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	runGit(t, other, "init", "-q")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	if !tracked(discoverForTest(t, root), filepath.Join(root, "lib.nix")) {
		t.Fatal("GIT_DIR from the environment replaced the workspace repository")
	}
}

func TestFlakeSearchStopsAtGit(t *testing.T) {
	root := t.TempDir()
	tree(t, root, "flake.nix", "{}", "proj/.git/HEAD", "", "proj/sub/a.nix", "{}")
	got, err := DetectRoot(filepath.Join(root, "proj", "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "proj"); got != want {
		t.Fatalf("DetectRoot() = %s, want %s", got, want)
	}
}

func TestCrawlOnlyRegularFiles(t *testing.T) {
	root := t.TempDir()
	tree(t, root, "a.nix", "{}", "d/default.nix", "{}")
	symlink(t, "a.nix", filepath.Join(root, "link.nix"))
	symlink(t, "d", filepath.Join(root, "dir.nix"))
	symlink(t, "gone", filepath.Join(root, "dangling.nix"))
	fifo.Make(t, filepath.Join(root, "pipe.nix"))
	files := discoverForTest(t, root).Files
	got := relativePaths(t, root, files)
	if len(got) != 3 || got[0] != "a.nix" || got[1] != "d/default.nix" || got[2] != "link.nix" {
		t.Fatalf("discover() = %v, want a.nix d/default.nix link.nix", got)
	}
	_ = os.Remove(filepath.Join(root, "pipe.nix"))
}
