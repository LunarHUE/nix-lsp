package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

func startKeeper(t *testing.T, start string, onChange func(Change)) *Keeper {
	t.Helper()
	keeper := newKeeper(onChange, time.Hour)
	t.Cleanup(keeper.Close)
	keeper.Start(start)
	waitIdle(t, keeper)
	return keeper
}

func waitIdle(t *testing.T, keeper *Keeper) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := keeper.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle() error = %v", err)
	}
}

func refs(literals ...string) []imports.Ref {
	out := make([]imports.Ref, len(literals))
	for i, literal := range literals {
		out[i].Literal = literal
	}
	return out
}

// checkTargets resolves each literal from source and compares it with the
// wanted status: tracked, untracked, unknown (present, no git claim), missing
// or unreadable.
func checkTargets(t *testing.T, keeper *Keeper, source string, want map[string]string) {
	t.Helper()
	for literal, status := range want {
		if got := describe(keeper.Resolve(source, refs(literal))[0].Target); got != status {
			t.Errorf("%s from %s is %s, want %s", literal, source, got, status)
		}
	}
}

func describe(target imports.Target) string {
	switch {
	case target.Exists == imports.Missing:
		return "missing"
	case target.Exists == imports.ExistenceUnknown:
		return "unreadable"
	case target.Git == imports.Tracked:
		return "tracked"
	case target.Git == imports.Untracked:
		return "untracked"
	}
	return "unknown"
}

// repoFixture writes files, commits none of them, and stages them all.
func repoFixture(t *testing.T, pathContent ...string) string {
	t.Helper()
	needGit(t)
	root := tree(t, t.TempDir(), pathContent...)
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	return root
}

func TestSkippedDirTracked(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", ".cache/x.nix", "{}", "data.json", "1", "dir/x.txt", "")
	tree(t, root, ".cache/new.nix", "{}", "newdir/x.txt", "")
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{
		"./.cache/x.nix":   "tracked",
		"./.cache/new.nix": "untracked",
		"./data.json":      "tracked",
		"./dir":            "tracked",
		"./newdir":         "untracked",
		"./.":              "tracked",
		"./gone.nix":       "missing",
		"./data.json/x":    "missing",
	})
}

func TestTrackedThroughDirSymlink(t *testing.T) {
	needGit(t)
	root := tree(t, t.TempDir(), "flake.nix", "{}", "real/default.nix", "{}", "real/sub/x.nix", "{}", "outside.nix", "{}")
	symlink(t, "real", filepath.Join(root, "ln"))
	symlink(t, "ln/sub/../sub", filepath.Join(root, "chain"))
	symlink(t, filepath.Join(root, "real"), filepath.Join(root, "abs"))
	symlink(t, "/", filepath.Join(root, "escape"))
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	symlink(t, "real", filepath.Join(root, "newln"))
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{
		"./ln":              "tracked",
		"./ln/sub/x.nix":    "tracked",
		"./chain/x.nix":     "tracked",
		"./newln/sub/x.nix": "untracked",
		"./abs/sub/x.nix":   "unknown",
		"./escape":          "unknown",
	})
}

func TestUntrackedLinkToTrackedFile(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a.nix", "{}")
	symlink(t, "a.nix", filepath.Join(root, "link.nix"))
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{
		"./a.nix": "tracked", "./link.nix": "untracked",
	})
}

func TestSourceFileSymlinkBase(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "lib/real.nix", "{}", "lib/near.nix", "{}")
	symlink(t, "lib/real.nix", filepath.Join(root, "link.nix"))
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "link.nix"), map[string]string{
		"./near.nix": "tracked", "./lib/near.nix": "missing",
	})
}

func TestSourceDirSymlinkStaysLexical(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a/b/x.nix", "{}", "a/only.nix", "{}", "top.nix", "{}")
	symlink(t, "a/b", filepath.Join(root, "ln"))
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "ln", "x.nix"), map[string]string{
		"../top.nix": "tracked", "../only.nix": "missing",
	})
}

// A workspace opened through a symlink, or from a subdirectory of the
// repository, accepts either spelling and knows the rest of the repository.
func TestAliasedSubdirectoryFlake(t *testing.T) {
	root := repoFixture(t, "sub/flake.nix", "{}", "shared.nix", "{}")
	tree(t, root, "new.nix", "{}")
	alias := filepath.Join(t.TempDir(), "alias")
	symlink(t, root, alias)
	keeper := startKeeper(t, filepath.Join(alias, "sub"), nil)
	for _, base := range []string{root, alias} {
		flake := filepath.Join(base, "sub", "flake.nix")
		checkTargets(t, keeper, flake, map[string]string{
			"./flake.nix": "tracked", "../shared.nix": "tracked", "../new.nix": "untracked",
		})
		if rel, ok := keeper.State().Rel(flake); !ok || rel != "flake.nix" {
			t.Errorf("Rel(%s) = %q, %v", flake, rel, ok)
		}
	}
}

func TestNestedRepoForeign(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	tree(t, root, "nested/x.nix", "{}")
	runGit(t, filepath.Join(root, "nested"), "init", "-q")
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./nested/x.nix": "unknown"})
}

func TestSubmoduleForeign(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	tree(t, root, "sub/x.nix", "{}")
	runGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub")
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./sub/x.nix": "unknown"})
}

// A linked worktree inside the checkout is another repository to the checkout,
// and a normal one when it is the workspace.
func TestLinkedWorktreeForeign(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "x.nix", "{}")
	runGit(t, root, "commit", "-qm", "x")
	runGit(t, root, "worktree", "add", "-q", "wt")
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./wt/x.nix": "unknown"})

	inside := filepath.Join(root, "wt")
	tree(t, inside, "new.nix", "{}")
	keeper = startKeeper(t, inside, nil)
	flake := filepath.Join(inside, "flake.nix")
	checkTargets(t, keeper, flake, map[string]string{"./x.nix": "tracked", "./new.nix": "untracked"})
	runGit(t, inside, "add", "new.nix")
	keeper.Poll()
	waitIdle(t, keeper)
	checkTargets(t, keeper, flake, map[string]string{"./new.nix": "tracked"})
}

func TestCorruptIndexUnknownTarget(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "x.nix", "{}")
	index := filepath.Join(root, ".git", "index")
	good, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, index, "DIRC junk junk junk junk junk junk")
	keeper := startKeeper(t, root, nil)
	flake := filepath.Join(root, "flake.nix")
	checkTargets(t, keeper, flake, map[string]string{"./x.nix": "unknown"})
	writeFile(t, index, string(good))
	keeper.Poll()
	waitIdle(t, keeper)
	checkTargets(t, keeper, flake, map[string]string{"./x.nix": "tracked"})
}

// Two index writes within one clock tick can leave the same stamp, so an index
// read right after it was written counts as changed until it is read again.
func TestFreshIndexIsReadAgain(t *testing.T) {
	root := repoFixture(t, "x.nix", "{}")
	index := filepath.Join(root, ".git", "index")
	stamp := func(at time.Time) repo {
		if err := os.Chtimes(index, at, at); err != nil {
			t.Fatal(err)
		}
		return readRepo(context.Background(), root, root, nil)
	}
	if stamp(time.Now().Add(-time.Hour)).changed(root) {
		t.Error("an old, untouched index counts as changed")
	}
	// On a busy machine git may take longer to answer than an index is fresh.
	for try := 0; !stamp(time.Now()).changed(root); try++ {
		if try == 20 {
			t.Fatal("an index written just before it was read counts as settled")
		}
	}
}

func TestEACCESUnknown(t *testing.T) {
	needNonRoot(t)
	root := repoFixture(t, "flake.nix", "{}", "locked/x.nix", "{}")
	chmod(t, filepath.Join(root, "locked"), 0)
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./locked/x.nix": "unreadable"})
}

func TestNoRepoUnknown(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "x.nix", "{}")
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./x.nix": "unknown"})
}

// A git that hangs, and leaves a child holding its output open, must not hold
// up discovery.
func TestGitTimeout(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "x.nix", "{}")
	fakeGit(t, "sleep 8 & wait")
	old := gitTimeout
	gitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { gitTimeout = old })
	began := time.Now()
	keeper := startKeeper(t, root, nil)
	if took := time.Since(began); took > 6*time.Second {
		t.Errorf("discovery took %v", took)
	}
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./x.nix": "unknown"})
}

func TestKeeperGitAdd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow this file name")
	}
	root := repoFixture(t, "flake.nix", "{}", "old.nix", "{}")
	tree(t, root, "new.nix", "{}", "d.nix/key", "k", "[on]*.nix", "{}")
	keeper := startKeeper(t, root, nil)
	ctx := context.Background()
	for _, name := range []string{"old.nix", "d.nix", "gone.nix", "*.nix", "../x.nix"} {
		if err := keeper.GitAdd(ctx, filepath.Join(root, name)); err == nil {
			t.Errorf("GitAdd(%s) error = nil", name)
		}
	}
	if err := keeper.GitAdd(ctx, filepath.Join(root, "[on]*.nix")); err != nil {
		t.Fatal(err)
	}
	if got := stagedFiles(t, root); got != "[on]*.nix flake.nix old.nix" {
		t.Errorf("staged %q", got)
	}
	// No file event follows a git add, so the Keeper refreshes by itself.
	waitIdle(t, keeper)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./[on]*.nix": "tracked"})

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := keeper.GitAdd(canceled, filepath.Join(root, "new.nix")); err == nil {
		t.Error("GitAdd() with a canceled context error = nil")
	}
	keeper.Close()
	if err := keeper.GitAdd(ctx, filepath.Join(root, "new.nix")); err == nil {
		t.Error("GitAdd() after Close error = nil")
	}
}
