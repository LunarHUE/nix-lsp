package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	modA = "module app\n\ngo 1.25.0\n\nrequire example.org/a v1.0.0\n"
	sumA = "example.org/a v1.0.0 h1:a=\nexample.org/a v1.0.0/go.mod h1:b=\nexample.org/b v1.0.0 h1:c=\n"
)

var (
	modB   = strings.Replace(modA, "a v1.0.0", "a v1.1.0", 1)
	goHere = LockUse{Attr: "vendorHash", Src: "./.", Sub: "."}
	goNear = LockUse{Attr: "vendorHash", Sub: "."}
)

// commit makes a repository of the files and returns its real path.
func commit(t *testing.T, pathContent ...string) string {
	t.Helper()
	needGit(t)
	root := tree(t, t.TempDir(), pathContent...)
	runGit(t, root, "init", "-q", "-b", "main")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-q", "-m", "one")
	return root
}

// locksOf returns what keeper finds for one hash in source.
func locksOf(t *testing.T, keeper *Keeper, source string, use LockUse) LockChange {
	t.Helper()
	keeper.TrackLocks(source, []LockUse{use})
	keeper.CheckLocks()
	waitLocks(t, keeper)
	if found := keeper.TrackLocks(source, []LockUse{use}); len(found) > 0 {
		return found[0]
	}
	return LockChange{}
}

func waitLocks(t *testing.T, keeper *Keeper) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := keeper.WaitLocks(ctx); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, keeper)
}

func TestLockChanges(t *testing.T) {
	files := []string{"flake.nix", "old", "app/a.nix", "old", "app/go.mod", modA, "app/go.sum", sumA}
	in := func(name string) func(string) string {
		return func(root string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	}
	app := in("app/a.nix")
	write := func(name, content string) func(*testing.T, string) {
		return func(t *testing.T, root string) { writeFile(t, in(name)(root), content) }
	}
	all := func(steps ...func(*testing.T, string)) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			for _, step := range steps {
				step(t, root)
			}
		}
	}
	run := func(args ...string) func(*testing.T, string) {
		return func(t *testing.T, root string) { runGit(t, root, args...) }
	}
	for _, tc := range []struct {
		name   string
		files  []string // instead of files
		change func(*testing.T, string)
		source func(string) string
		use    LockUse
		want   string
	}{
		{name: "nothing", change: func(*testing.T, string) {}, source: app, use: goHere},
		{name: "require", change: write("app/go.mod", modB), source: app, use: goHere, want: "go.mod"},
		{name: "staged", change: all(write("app/go.mod", modB), run("add", ".")), source: app, use: goHere, want: "go.mod"},
		{name: "sum only", change: write("app/go.sum", strings.Replace(sumA, "h1:c", "h1:d", 1)), source: app, use: goHere, want: "go.sum"},
		{name: "go line", change: write("app/go.mod", strings.Replace(modA, "1.25.0", "1.26.0", 1)), source: app, use: goHere},
		{name: "sum order", change: write("app/go.sum", "example.org/b v1.0.0 h1:c=\nexample.org/a v1.0.0/go.mod h1:b=\nexample.org/a v1.0.0 h1:a=\n"), source: app, use: goHere},
		{name: "CRLF only", change: write("app/go.mod", strings.ReplaceAll(modA, "\n", "\r\n")), source: app, use: goHere},
		{name: "CRLF and require", change: write("app/go.mod", strings.ReplaceAll(modB, "\n", "\r\n")), source: app, use: goHere, want: "go.mod"},
		{name: "committed", change: all(write("app/go.mod", modB), run("commit", "-qam", "two")), source: app, use: goHere},
		{name: "new Nix file", change: all(write("app/go.mod", modB), write("app/new.nix", "new")), source: in("app/new.nix"), use: goHere},
		{name: "new lock file", change: write("go.mod", modB), source: in("flake.nix"), use: goHere},
		{name: "new sum", files: []string{"a.nix", "old", "go.mod", modA}, change: write("go.sum", sumA), source: in("a.nix"), use: goHere},
		{name: "no lock file", change: func(t *testing.T, root string) { remove(t, in("app/go.mod")(root)) }, source: app, use: goHere},
		{name: "conflict from a stash", change: write("app/go.mod", modB+"<<<<<<< a\n=======\n>>>>>>> b\n"), source: app, use: goHere},
		{name: "merging", change: all(write("app/go.mod", modB), write(".git/MERGE_HEAD", "")), source: app, use: goHere},
		{name: "rebasing", change: all(write("app/go.mod", modB), write(".git/rebase-merge/onto", "")), source: app, use: goHere},
		{name: "applying", change: all(write("app/go.mod", modB), write(".git/rebase-apply/onto", "")), source: app, use: goHere},

		// Where the lock file is.
		{name: "src is elsewhere", change: write("app/go.mod", modB), source: in("flake.nix"), use: LockUse{Attr: "vendorHash", Src: "./app", Sub: "."}, want: "app/go.mod"},
		{name: "src has none", change: write("app/go.mod", modB), source: app, use: LockUse{Attr: "vendorHash", Src: "../.", Sub: "."}},
		{name: "sub", change: write("app/go.mod", modB), source: in("flake.nix"), use: LockUse{Attr: "vendorHash", Src: "./.", Sub: "app"}, want: "app/go.mod"},
		{name: "nearest is next to it", change: write("app/go.mod", modB), source: app, use: goNear, want: "go.mod"},
		{name: "nearest is above", files: []string{"go.mod", modA, "a/b/p.nix", "old"}, change: write("go.mod", modB), source: in("a/b/p.nix"), use: goNear, want: "go.mod"},
		{name: "nearest hides the one above", files: []string{"go.mod", modA, "a/go.mod", modA, "a/b/p.nix", "old"}, change: write("go.mod", modB), source: in("a/b/p.nix"), use: goNear},
		{name: "nearest with a sub", files: []string{"go.mod", modA, "x/go.mod", modA, "nix/p.nix", "old"}, change: write("x/go.mod", modB), source: in("nix/p.nix"), use: LockUse{Attr: "vendorHash", Sub: "x"}, want: "x/go.mod"},
		{name: "outside the repository", change: write("app/go.mod", modB), source: app, use: LockUse{Attr: "vendorHash", Src: "../../..", Sub: "."}},

		// The other package managers.
		{name: "cargo", files: []string{"p.nix", "old", "Cargo.lock", "[[package]]\nname = \"a\"\nversion = \"1\"\nsource = \"registry\"\nchecksum = \"x\"\n"},
			change: write("Cargo.lock", "[[package]]\nname = \"a\"\nversion = \"2\"\nsource = \"registry\"\nchecksum = \"y\"\n"), source: in("p.nix"), use: LockUse{Attr: "cargoHash", Src: "./.", Sub: "."}, want: "Cargo.lock"},
		{name: "npm", files: []string{"p.nix", "old", "package-lock.json", `{"packages": {"node_modules/a": {"version": "1"}}}`},
			change: write("package-lock.json", `{"packages": {"node_modules/a": {"version": "2"}}}`), source: in("p.nix"), use: LockUse{Attr: "npmDepsHash", Src: "./.", Sub: "."}, want: "package-lock.json"},
		{name: "npm prefers the shrinkwrap", files: []string{"p.nix", "old", "npm-shrinkwrap.json", `{"packages": {}}`, "package-lock.json", `{"packages": {}}`},
			change: write("package-lock.json", `{"packages": {"node_modules/a": {"version": "2"}}}`), source: in("p.nix"), use: LockUse{Attr: "npmDepsHash", Src: "./.", Sub: "."}},
		{name: "another kind of lock", change: write("app/go.mod", modB), source: app, use: LockUse{Attr: "cargoHash", Src: "./.", Sub: "."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.files == nil {
				tc.files = files
			}
			root := commit(t, tc.files...)
			tc.change(t, root)
			got := locksOf(t, startKeeper(t, root, nil), tc.source(root), tc.use)
			want := LockChange{}
			if tc.want != "" {
				want = LockChange{File: tc.want, Nix: "old"}
			}
			if got != want {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestLockChangesWithoutCommits(t *testing.T) {
	needGit(t)
	root := tree(t, t.TempDir(), "a.nix", "old", "go.mod", modA)
	source := filepath.Join(root, "a.nix")
	keeper := startKeeper(t, root, nil)
	if got := locksOf(t, keeper, source, goHere); got.File != "" {
		t.Errorf("outside git: %+v", got)
	}
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	writeFile(t, filepath.Join(root, "go.mod"), modB)
	if got := locksOf(t, keeper, source, goHere); got.File != "" {
		t.Errorf("before the first commit: %+v", got)
	}
	runGit(t, root, "commit", "-q", "-m", "one")
	if got := locksOf(t, keeper, source, goHere); got.File != "go.mod" {
		t.Errorf("after the first commit: %+v", got)
	}
}

func TestLockChangesInWorktreeAndSubmodule(t *testing.T) {
	main := commit(t, "a.nix", "old", "go.mod", modA)
	worktree := filepath.Join(filepath.Dir(tree(t, t.TempDir(), "x", "")), "linked")
	runGit(t, main, "worktree", "add", "-q", worktree)
	worktree = tree(t, worktree)
	t.Cleanup(func() { os.RemoveAll(worktree) })
	outer := commit(t, "b.nix", "old", "go.mod", modA)
	runGit(t, outer, "-c", "protocol.file.allow=always", "submodule", "add", "-q", main, "sub")
	runGit(t, outer, "commit", "-q", "-m", "two")
	sub := filepath.Join(outer, "sub")

	for name, root := range map[string]string{"worktree": worktree, "submodule": sub} {
		if info, err := os.Lstat(filepath.Join(root, ".git")); err != nil || info.IsDir() {
			t.Fatalf("%s: .git is no file: %v", name, err)
		}
		source := filepath.Join(root, "a.nix")
		keeper := startKeeper(t, root, nil)
		if got := locksOf(t, keeper, source, goHere); got.File != "" {
			t.Errorf("%s: unchanged: %+v", name, got)
		}
		writeFile(t, filepath.Join(root, "go.mod"), modB)
		if got := locksOf(t, keeper, source, goHere); got != (LockChange{"go.mod", "old"}) {
			t.Errorf("%s: changed: %+v", name, got)
		}
		runGit(t, root, "commit", "-qam", "both")
		if got := locksOf(t, keeper, source, goHere); got.File != "" {
			t.Errorf("%s: committed: %+v", name, got)
		}
	}

	// The lock files of a repository and its submodule have nothing to do with the
	// Nix files of the other.
	keeper := startKeeper(t, outer, nil)
	writeFile(t, filepath.Join(sub, "go.mod"), modA+"require example.org/z v1.0.0\n")
	if got := locksOf(t, keeper, filepath.Join(outer, "b.nix"), LockUse{Attr: "vendorHash", Src: "./sub", Sub: "."}); got.File != "" {
		t.Errorf("from outside the submodule: %+v", got)
	}
	remove(t, filepath.Join(sub, "go.mod"))
	writeFile(t, filepath.Join(outer, "go.mod"), modB)
	if got := locksOf(t, keeper, filepath.Join(sub, "a.nix"), goNear); got.File != "" {
		t.Errorf("above the submodule: %+v", got)
	}
}

func TestLockChangesThroughSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	root := commit(t, "app/a.nix", "old", "app/go.mod", modA)
	writeFile(t, filepath.Join(root, "app/go.mod"), modB)
	link := filepath.Join(t.TempDir(), "link")
	symlink(t, root, link)
	if got := locksOf(t, startKeeper(t, link, nil), filepath.Join(link, "app/a.nix"), goHere); got.File != "go.mod" {
		t.Errorf("got %+v", got)
	}
}

// TestLockChangesRefresh checks that Poll alone notices what changes the answer, and
// that only a new answer makes the Keeper report the file.
func TestLockChangesRefresh(t *testing.T) {
	root := commit(t, "a.nix", "old", "go.mod", modA, "other.nix", "")
	source, lock := filepath.Join(root, "a.nix"), filepath.Join(root, "go.mod")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	uses := []LockUse{goHere}
	poll := func() string {
		keeper.Poll()
		waitLocks(t, keeper)
		waitIdle(t, keeper)
		affected, _ := log.take()
		return affected
	}
	keeper.TrackLocks(source, uses)
	waitLocks(t, keeper)
	log.take()
	step := func(name, affected, file string) {
		t.Helper()
		if got := poll(); got != affected {
			t.Errorf("%s: affected %q, want %q", name, got, affected)
		}
		found := keeper.LockChanges(source, uses)
		if got := len(found) > 0 && found[0].File != ""; got != (file != "") {
			t.Errorf("%s: found %+v, want %q", name, found, file)
		}
	}
	step("nothing", "", "")
	writeFile(t, lock, modB)
	step("changed", "a.nix", "go.mod")
	step("again", "", "go.mod")
	writeFile(t, lock, modB+"\n// more\n")
	step("still changed", "", "go.mod")
	writeFile(t, lock, modA)
	step("restored", "a.nix", "")
	writeFile(t, lock, modB)
	step("changed again", "a.nix", "go.mod")
	// Moves HEAD but not the index.
	runGit(t, root, "add", "go.mod")
	step("staged", "", "go.mod")
	tree, err := git(context.Background(), root, "write-tree")
	if err != nil {
		t.Fatal(err)
	}
	next, err := git(context.Background(), root, "commit-tree", "-p", "HEAD", "-m", "two", strings.TrimSpace(tree))
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "update-ref", "HEAD", strings.TrimSpace(next))
	step("committed", "a.nix", "")
	runGit(t, root, "reset", "-q", "--soft", "HEAD^")
	step("reset", "a.nix", "go.mod")
	runGit(t, root, "pack-refs", "--all")
	step("packed", "", "go.mod")
}

// TestLocksReadGitRarely counts the git commands that polls and edits run.
func TestLocksReadGitRarely(t *testing.T) {
	root := commit(t, "a.nix", "old", "b.nix", "old", "go.mod", modA)
	count := filepath.Join(t.TempDir(), "count")
	fakeGit(t, `case "$*" in *cat-file*) echo x >> `+count+`;; esac; exec "$GIT" "$@"`)
	writeFile(t, filepath.Join(root, "go.mod"), modB)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "go.mod"), old, old); err != nil {
		t.Fatal(err)
	}
	keeper := startKeeper(t, root, nil)
	for range 3 {
		for _, name := range []string{"a.nix", "b.nix"} {
			if got := locksOf(t, keeper, filepath.Join(root, name), goHere); got.File != "go.mod" {
				t.Fatalf("%s: got %+v", name, got)
			}
		}
	}
	out, err := os.ReadFile(count)
	if err != nil {
		t.Fatal(err)
	}
	// The lock file once, and each Nix file once.
	if got := strings.Count(string(out), "x"); got != 3 {
		t.Errorf("read %d objects, want 3", got)
	}
}

// TestLocksDoNotWaitForGit checks that a git that hangs holds up neither the caller nor
// Close.
func TestLocksDoNotWaitForGit(t *testing.T) {
	root := commit(t, "a.nix", "old", "go.mod", modA)
	writeFile(t, filepath.Join(root, "go.mod"), modB)
	keeper := newKeeper(nil, time.Hour)
	keeper.Start(root)
	waitIdle(t, keeper)
	started := filepath.Join(t.TempDir(), "started")
	fakeGit(t, `: > `+started+`; exec sleep 60`)
	begin := time.Now()
	keeper.TrackLocks(filepath.Join(root, "a.nix"), []LockUse{goHere})
	waitFile(t, started)
	keeper.TrackLocks(filepath.Join(root, "a.nix"), []LockUse{goHere})
	keeper.Close()
	if took := time.Since(begin); took > 8*time.Second {
		t.Errorf("took %v", took)
	}
}
