package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

func wantFiles(t *testing.T, when string, state *State, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := relativePaths(t, state.Root, state.Files); !slices.Equal(got, want) {
		t.Errorf("%s: files\n %v, want\n %v", when, got, want)
	}
}

// logGit makes every git process add its arguments to the file it returns.
func logGit(t *testing.T) (count func(name string) int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "log")
	writeFile(t, log, "")
	fakeGit(t, `echo "$*" >> '`+log+`'
exec "$GIT" "$@"`)
	return func(name string) int {
		t.Helper()
		content, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(content), name)
	}
}

func TestIgnoredDirectoriesAreLeftOut(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "sub/a.nix", "{}", ".gitignore", "/out/\nforced/\n*.tmp\n/secret.nix\n!keep.tmp\n", "sub/.gitignore", "vendor\n")
	magic := ":(glob)x/a.nix" // git gives a leading colon a meaning
	if runtime.GOOS == "windows" {
		magic = "(glob)x/a.nix" // no name can have a colon
	}
	exclude := filepath.Join(t.TempDir(), "exclude")
	writeFile(t, exclude, "global/\n")
	runGit(t, root, "config", "core.excludesFile", exclude)
	writeFile(t, filepath.Join(root, ".git", "info", "exclude"), "private/\n")
	tree(t, root,
		"out/a.nix", "{}", "out/deep/b.nix", "{}",
		"sub/vendor/a.nix", "{}", "vendor/a.nix", "{}",
		"new/a.tmp/a.nix", "{}", "new/keep.tmp/a.nix", "{}", "new/b.nix", "{}",
		"private/a.nix", "{}", "global/a.nix", "{}",
		"forced/kept/a.nix", "{}", "forced/kept/b.nix", "{}", "forced/other/a.nix", "{}",
		"secret.nix", "{}", // only directories are left out
		magic, "{}",
	)
	runGit(t, root, "add", "-f", "forced/kept/a.nix")
	want := []string{
		"flake.nix", "sub/a.nix", "vendor/a.nix", "new/keep.tmp/a.nix", "new/b.nix",
		"forced/kept/a.nix", "forced/kept/b.nix", "secret.nix", magic,
	}
	wantFiles(t, "whole", discoverForTest(t, root), want...)
	wantFiles(t, "sub", discoverForTest(t, filepath.Join(root, "sub")), want...)

	link := filepath.Join(t.TempDir(), "link")
	symlink(t, root, link)
	wantFiles(t, "through a symlink", discoverForTest(t, link), want...)

	// Who opens an ignored directory wants to see it.
	tree(t, root, "out/flake.nix", "{}", "forced/flake.nix", "{}")
	wantFiles(t, "opened", discoverForTest(t, filepath.Join(root, "out")), "a.nix", "deep/b.nix", "flake.nix")
	wantFiles(t, "opened with tracked files", discoverForTest(t, filepath.Join(root, "forced")),
		"flake.nix", "kept/a.nix", "kept/b.nix", "other/a.nix")
	tree(t, root, "sub/flake.nix", "{}")
	wantFiles(t, "opened below the top", discoverForTest(t, filepath.Join(root, "sub")), "a.nix", "flake.nix")
}

func TestIgnoredInOtherRepositories(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", ".gitignore", "out/\n/gone/\n")
	module := repoFixture(t, "a.nix", "{}")
	runGit(t, module, "commit", "-qm", "x")
	runGit(t, root, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", module, "module")
	tree(t, root, "module/new/out/b.nix", "{}", "clone/out/a.nix", "{}", "clone/a.nix", "{}", "gone/clone/a.nix", "{}", "new/out/a.nix", "{}")
	runGit(t, filepath.Join(root, "clone"), "init", "-q")
	runGit(t, filepath.Join(root, "gone", "clone"), "init", "-q")
	// The outer repository has no say in another one.
	wantFiles(t, "whole", discoverForTest(t, root), "flake.nix", "module/a.nix", "module/new/out/b.nix", "clone/a.nix", "clone/out/a.nix")
}

// An open file in an ignored directory is not part of the flake, and neither git nor
// its owner wants it to be.
func TestImportsAroundIgnoredDirectories(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a.nix", "{}", ".gitignore", "/out/\n")
	tree(t, root, "out/a.nix", "{}", "out/b.nix", "{}", "new.nix", "{}")
	keeper := startKeeper(t, root, nil)
	inside, outside := filepath.Join(root, "out", "a.nix"), filepath.Join(root, "a.nix")
	check := func(when, source, literal, target string, want imports.GitStatus) {
		t.Helper()
		got := keeper.Resolve(source, refs(literal))[0]
		if got.Path != filepath.Join(root, target) || got.Exists != imports.Present || got.Git != want {
			t.Errorf("%s: %s in %s = %+v, want %s with status %v", when, literal, source, got.Target, target, want)
		}
	}
	check("ignored", inside, "./b.nix", "out/b.nix", imports.GitUnknown)
	check("ignored", inside, "../new.nix", "new.nix", imports.GitUnknown)
	check("ignored", inside, "../a.nix", "a.nix", imports.Tracked)
	check("ignored", outside, "./out/b.nix", "out/b.nix", imports.Untracked)

	var log changeLog
	keeper = startKeeper(t, root, log.add)
	keeper.SetOpen(inside, true)
	keeper.Track(inside, refs("./b.nix"))
	keeper.Track(outside, refs("./out/b.nix"))
	log.take()
	remove(t, filepath.Join(root, "out", "b.nix"))
	keeper.Touch(filepath.Join(root, "out", "b.nix"))
	waitIdle(t, keeper)
	log.expect(t, "deleted", "a.nix a.nix", "")
}

// TestIgnoredFollowsChanges compares a Keeper that hears of each change with a fresh
// one. The steps marked quiet reach it only by its look at the disk.
func TestIgnoredFollowsChanges(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "sub/a.nix", "{}", "sub/b.nix", "{}", "keep/x.txt", "")
	tree(t, root, "out/a.nix", "{}", "sub/gen/a.nix", "{}", "new/deep/a.nix", "{}")
	keeper := startKeeper(t, root, nil)
	inside := filepath.Join(root, "out", "a.nix")
	keeper.SetOpen(inside, true)
	keeper.Track(inside, refs("../new/deep/a.nix"))
	path := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	step := func(name string, touch ...string) {
		t.Helper()
		if len(touch) == 0 {
			keeper.Poll()
		}
		for i := range touch {
			touch[i] = path(touch[i])
		}
		if len(touch) > 0 {
			keeper.Touch(touch...)
		}
		waitIdle(t, keeper)
		fresh := discoverForTest(t, root)
		wantFiles(t, name, keeper.State(), relativePaths(t, root, fresh.Files)...)
		if !slices.Equal(keeper.State().ignored, fresh.ignored) {
			t.Errorf("%s: ignored %v, want %v", name, keeper.State().ignored, fresh.ignored)
		}
		got := keeper.records[inside]
		if want := newRecord(inside, newProber(fresh).probe(inside, refs("../new/deep/a.nix"))); !got.equal(want) {
			t.Errorf("%s: record %+v, want %+v", name, got, want)
		}
	}
	has := func(name string, want bool) {
		t.Helper()
		if got := keeper.State().hasFile(path(name)); got != want {
			t.Errorf("%s is read: %v, want %v", name, got, want)
		}
	}
	has("out/a.nix", true)
	writeFile(t, path(".gitignore"), "/out/\n/built/\n")
	step("quiet: new .gitignore")
	has("out/a.nix", false)
	writeFile(t, path("sub/.gitignore"), "gen/\n")
	step("quiet: new .gitignore below")
	has("sub/gen/a.nix", false)
	writeFile(t, path("sub/.gitignore"), "gem/\n")
	step("quiet: same size")
	has("sub/gen/a.nix", true)
	writeFile(t, path("new/.gitignore"), "/deep\n")
	step("reported .gitignore", "new/.gitignore")
	has("new/deep/a.nix", false)
	remove(t, path("new/.gitignore"))
	step("quiet: .gitignore deleted")
	has("new/deep/a.nix", true)
	writeFile(t, path(".git/info/exclude"), "new/\n")
	step("quiet: exclude file")
	has("new/deep/a.nix", false)
	writeFile(t, path(".git/info/exclude"), "")
	step("quiet: exclude file emptied")

	runGit(t, root, "add", "-f", "out/a.nix")
	step("tracked", ".git/index")
	has("out/a.nix", true)
	tree(t, root, "out/b.nix", "{}", "out/c/d.nix", "{}")
	step("next to a tracked file", "out/b.nix", "out/c/d.nix")
	has("out/b.nix", true)
	has("out/c/d.nix", false)
	runGit(t, root, "rm", "-q", "--cached", "out/a.nix")
	step("quiet: no longer tracked")
	has("out/a.nix", false)
	tree(t, root, "out/new.nix", "{}", "out/new/e.nix", "{}")
	step("new files in an ignored directory", "out/new.nix", "out/new/e.nix")

	tree(t, root, "built/a.nix", "{}", "built/deep/b.nix", "{}", "fresh/a.nix", "{}", "fresh/built/a.nix", "{}")
	step("new directories", "built/deep/b.nix", "built/a.nix", "fresh/a.nix")
	has("built/a.nix", false)
	has("fresh/built/a.nix", true)
	tree(t, root, "other/.gitignore", "x/\n", "other/a.nix", "{}", "other/x/a.nix", "{}")
	step("a new directory with a .gitignore", "other/a.nix")
	has("other/x/a.nix", false)
	writeFile(t, path("other/.gitignore"), "\n")
	step("quiet: that .gitignore changes")
	has("other/x/a.nix", true)
	remove(t, path("built"))
	step("an ignored directory is deleted", "built/a.nix")
	remove(t, path(".git"))
	step("quiet: no repository")
	has("out/a.nix", true)
}

// Without an answer from git, everything is read.
func TestIgnoreNeedsGit(t *testing.T) {
	all := []string{"flake.nix", "new/a.nix", "out/a.nix", "out/deep/a.nix"}
	fixture := func(t *testing.T) string {
		root := repoFixture(t, "flake.nix", "{}", ".gitignore", "/out/\n")
		tree(t, root, "new/a.nix", "{}", "out/a.nix", "{}", "out/deep/a.nix", "{}")
		return root
	}
	for name, script := range map[string]string{
		"fails": `case "$*" in *check-ignore*) exit 128;; esac
exec "$GIT" "$@"`,
		"stops halfway": `case "$*" in *check-ignore*) "$GIT" "$@" | head -c 30; exit;; esac
exec "$GIT" "$@"`,
		"answers nonsense": `case "$*" in *check-ignore*) printf "a\\0b\\0c\\0d\\0"; exit;; esac
exec "$GIT" "$@"`,
		"nothing works": `exit 1`,
	} {
		t.Run(name, func(t *testing.T) {
			root := fixture(t)
			fakeGit(t, script)
			wantFiles(t, "whole", discoverForTest(t, root), all...)
		})
	}
	t.Run("index fails", func(t *testing.T) {
		root := fixture(t)
		runGit(t, root, "add", "-f", "out/a.nix")
		fakeGit(t, `case "$*" in ls-files*) exit 128;; esac
exec "$GIT" "$@"`)
		keeper := startKeeper(t, root, nil)
		tree(t, root, "out/late/a.nix", "{}")
		keeper.Touch(filepath.Join(root, "out", "late", "a.nix"))
		waitIdle(t, keeper)
		wantFiles(t, "a new directory", keeper.State(), append([]string{"out/late/a.nix"}, all...)...)
	})
	t.Run("hangs", func(t *testing.T) {
		root := fixture(t)
		old := gitTimeout
		gitTimeout = 300 * time.Millisecond
		t.Cleanup(func() { gitTimeout = old })
		fakeGit(t, `case "$*" in *check-ignore*) sleep 20;; esac
exec "$GIT" "$@"`)
		wantFiles(t, "whole", discoverForTest(t, root), all...)
	})
	t.Run("no git", func(t *testing.T) {
		root := fixture(t)
		t.Setenv("PATH", t.TempDir())
		wantFiles(t, "whole", discoverForTest(t, root), all...)
	})
	t.Run("no repository", func(t *testing.T) {
		root := fixture(t)
		remove(t, filepath.Join(root, ".git"))
		wantFiles(t, "whole", discoverForTest(t, root), all...)
	})
	t.Run("no buffering", func(t *testing.T) {
		root := fixture(t)
		t.Setenv("GIT_FLUSH", "0")
		wantFiles(t, "whole", discoverForTest(t, root), "flake.nix", "new/a.nix")
	})
}

func TestGitProcesses(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a/a.nix", "{}", "b/c/a.nix", "{}", ".gitignore", "/out*/\n")
	hourAgo := time.Now().Add(-time.Hour)
	for _, name := range []string{"index", "info/exclude", "../.gitignore"} { // new ones are read twice
		if err := os.Chtimes(filepath.Join(root, ".git", name), hourAgo, hourAgo); err != nil {
			t.Fatal(err)
		}
	}
	count := logGit(t)
	keeper := startKeeper(t, root, nil)
	expect := func(when string, all, ignore int) {
		t.Helper()
		if a, i := count("\n"), count("check-ignore"); a != all || i != ignore {
			t.Errorf("%s: %d git processes, %d of them check-ignore, want %d and %d", when, a, i, all, ignore)
		}
	}
	expect("nothing untracked", 2, 0)
	for _, name := range []string{"out1", "out2", "out3", "new/x", "new/y"} {
		tree(t, root, name+"/a.nix", "{}")
	}
	keeper.Touch()
	waitIdle(t, keeper)
	expect("five untracked directories", 5, 1)
	keeper.Poll()
	keeper.Touch(filepath.Join(root, "a", "a.nix"), filepath.Join(root, "out1", "a.nix"))
	waitIdle(t, keeper)
	keeper.Poll()
	waitIdle(t, keeper)
	expect("saves", 5, 1)
	tree(t, root, "out4/a.nix", "{}", "new2/a.nix", "{}")
	keeper.Touch(filepath.Join(root, "out4", "a.nix"), filepath.Join(root, "new2", "a.nix"))
	waitIdle(t, keeper)
	expect("new directories", 6, 2)
	wantFiles(t, "at the end", keeper.State(), "flake.nix", "a/a.nix", "b/c/a.nix", "new/x/a.nix", "new/y/a.nix", "new2/a.nix")
}

func TestIgnoreStopsWithContext(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	tree(t, root, "new/a.nix", "{}")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := discover(ctx, root); err == nil {
		t.Error("discover() error = nil after its context ended")
	}
}

// A refresh may come while "git init" runs.
func TestHalfMadeRepositoryIsReadAgain(t *testing.T) {
	needGit(t)
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", ".git/refs/x", "")
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, ".git"), hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	keeper := startKeeper(t, root, nil)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./a.nix": "unknown"})
	runGit(t, root, "init", "-q")
	keeper.Poll()
	waitIdle(t, keeper)
	checkTargets(t, keeper, filepath.Join(root, "flake.nix"), map[string]string{"./a.nix": "untracked"})
}

func TestIgnores(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "sub/a.nix", "{}", ".gitignore", "/out/\ngen\n")
	tree(t, root, "out/deep/a.go", "", "sub/gen/a.go", "", "sub/new/a.go", "")
	for _, start := range []string{root, filepath.Join(root, "sub")} {
		s := discoverForTest(t, start)
		for dir, want := range map[string]bool{
			".": false, "sub": false, "sub/new": false, "sub/gen": true, "sub/gen/deep": true, "out": true, "out/deep": true, "../other": false,
		} {
			if got := s.Ignores(t.Context(), filepath.Join(root, dir)); got != want {
				t.Errorf("from %s, Ignores(%s) = %v", start, dir, got)
			}
		}
	}
	if s := (&State{}); s.Ignores(t.Context(), filepath.Join(root, "out")) {
		t.Error("a session without a folder ignores a directory")
	}
	plain := t.TempDir()
	tree(t, plain, "flake.nix", "{}", ".gitignore", "out\n", "out/a.go", "")
	if discoverForTest(t, plain).Ignores(t.Context(), filepath.Join(plain, "out")) {
		t.Error("a directory outside git is ignored")
	}
}
