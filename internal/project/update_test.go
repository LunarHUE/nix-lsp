package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"
)

// TestUpdateLooksAtWhatChanged counts the refs that each change makes the Keeper
// follow again. Reading the whole workspace would follow all of them.
func TestUpdateLooksAtWhatChanged(t *testing.T) {
	needGit(t)
	root := repoFixture(t, "flake.nix", "{}", "default.nix", "{}", "b/default.nix", "{}", "b/c.nix", "{}")
	keeper := startKeeper(t, root, nil)
	for i := range 50 {
		name := fmt.Sprintf("p%d/a.nix", i)
		tree(t, root, name, "{}")
		// The last one is a package with the name of a directory nobody reads.
		keeper.Track(filepath.Join(root, name), refs("..", "../b", "../b/c.nix", "../b/new.nix", "./result"))
	}
	keeper.Touch()
	waitIdle(t, keeper)

	path := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	step := func(name string, want int, touch string) {
		t.Helper()
		touched := map[string]bool{}
		if touch != "" {
			touched[path(touch)] = true
		}
		d := update(context.Background(), root, keeper.State(), touched)
		if d == nil {
			t.Fatalf("%s: needs the whole workspace", name)
		}
		got := 0
		keeper.mu.Lock()
		for source, r := range keeper.suspectsLocked(d) {
			got += len(d.moved.leads(d.next, source, r))
		}
		keeper.mu.Unlock()
		if got != want {
			t.Errorf("%s: follows %d refs again, want %d", name, got, want)
		}
		keeper.Touch(path(touch))
		waitIdle(t, keeper)
	}
	const result = 50 // "./result" is never sure
	step("save", result, "flake.nix")
	// A source with a missing import may have looked while this one was gone.
	step("save an import", result+50, "b/c.nix")
	tree(t, root, "b/other.nix", "{}")
	step("create", result, "b/other.nix")
	remove(t, path("b/other.nix"))
	step("delete", result, "b/other.nix")
	tree(t, root, "b/new.nix", "{}")
	step("create an import", result+50, "b/new.nix")
	remove(t, path("default.nix"))
	step("delete a default.nix", result+50, "default.nix")
	runGit(t, root, "add", "b/new.nix")
	step("stage an import", result+50, ".git/index")
	remove(t, path("b"))
	step("delete a directory", result+150, "b/c.nix")
}

// The editor reports some of the files in a directory that came or went, or only
// the directory.
func TestDirectoryComesAndGoes(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	keeper.Track(filepath.Join(root, "a.nix"), refs("./d/e/x.nix"))
	log.take()
	for _, touch := range []string{"d/e/x.nix", "d/y.nix", "d"} {
		tree(t, root, "d/e/x.nix", "{}", "d/y.nix", "{}")
		keeper.Touch(filepath.Join(root, filepath.FromSlash(touch)))
		waitIdle(t, keeper)
		log.expect(t, touch+" created", "a.nix x.nix y.nix", "")
		remove(t, filepath.Join(root, "d"))
		keeper.Touch(filepath.Join(root, filepath.FromSlash(touch)))
		waitIdle(t, keeper)
		log.expect(t, touch+" deleted", "a.nix", "x.nix y.nix")
	}
}

// Git and many editors replace a file, so a source can be tracked while its import
// is gone. By the time of the refresh nothing seems to have changed.
func TestImportGoneForAMoment(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", "x.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.take()
	a, x := filepath.Join(root, "a.nix"), filepath.Join(root, "x.nix")
	remove(t, x)
	keeper.Track(a, refs("./x.nix"))
	writeFile(t, x, "{}")
	keeper.Touch(x)
	waitIdle(t, keeper)
	log.expect(t, "replaced", "a.nix x.nix", "")
}

// A symlink is in the workspace only while it leads to a file.
func TestSymlinkFollowsItsTarget(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}")
	symlink(t, "a.nix", filepath.Join(root, "ln.nix"))
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.take()
	a := filepath.Join(root, "a.nix")
	remove(t, a)
	keeper.Touch(a)
	waitIdle(t, keeper)
	log.expect(t, "target deleted", "", "a.nix ln.nix")
	writeFile(t, a, "{}")
	keeper.Touch(a)
	waitIdle(t, keeper)
	log.expect(t, "target created", "a.nix ln.nix", "")
}

// Poll finds what the editor never reported, but only after a refresh that did not
// read the whole workspace.
func TestPollSweeps(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", "d/x.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.take()
	poll := func(name, affected, removed string) {
		t.Helper()
		keeper.Poll()
		waitIdle(t, keeper)
		log.expect(t, name, affected, removed)
	}
	keeper.sweep = 0
	if err := os.RemoveAll(filepath.Join(root, "d")); err != nil {
		t.Fatal(err)
	}
	poll("no refresh yet", "", "")
	keeper.Touch(filepath.Join(root, "a.nix"))
	waitIdle(t, keeper)
	log.expect(t, "saved", "a.nix", "")
	keeper.sweep = time.Hour
	poll("too early", "", "")
	keeper.sweep = 0
	poll("swept", "", "x.nix")
}

// Compact changes where the records are, not what they say.
func TestCompactKeepsRecords(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", "b.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.take()
	a, b := filepath.Join(root, "a.nix"), filepath.Join(root, "b.nix")
	keeper.Track(a, refs("./x.nix", "./b.nix"))
	keeper.Track(b, refs("./y.nix"))
	keeper.Compact()
	keeper.Touch()
	waitIdle(t, keeper)
	log.expect(t, "compacted", "", "")
	tree(t, root, "x.nix", "{}", "y.nix", "{}")
	// One call, because two may lead to one refresh or to two.
	keeper.Touch(filepath.Join(root, "x.nix"), filepath.Join(root, "y.nix"))
	waitIdle(t, keeper)
	log.expect(t, "imports created", "a.nix b.nix x.nix y.nix", "")
}

// The tracked names are cut out of the paths of the workspace files, however the
// repository, the workspace and the name it was opened by relate.
func TestTrackedNamesShareText(t *testing.T) {
	needGit(t)
	base := tree(t, t.TempDir(), "top/ws/a.nix", "{}", "top/ws/a/b.nix", "{}", "top/ws/a-c.nix", "{}", "top/ws/z.txt", "", "top/x.nix", "{}")
	top := filepath.Join(base, "top")
	runGit(t, top, "init", "-q")
	runGit(t, top, "add", ".")
	writeFile(t, filepath.Join(top, "ws", "new.nix"), "{}")
	symlink(t, filepath.Join("top", "ws"), filepath.Join(base, "link"))
	for _, root := range []string{top, filepath.Join(top, "ws"), filepath.Join(base, "link")} {
		state, err := discover(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(state.repo.tracked); got != 5 {
			t.Errorf("%s: %d tracked names, want 5: %v", root, got, state.repo.tracked)
		}
		for _, name := range []string{"ws/a.nix", "ws/a/b.nix", "ws/a-c.nix", "ws/z.txt", "x.nix"} {
			if _, ok := state.repo.tracked[name]; !ok {
				t.Errorf("%s: %s is not tracked", root, name)
			}
		}
		ends := map[*byte]bool{}
		for _, file := range state.Files {
			ends[unsafe.StringData(file[len(file)-1:])] = true
		}
		shared := 0
		for name := range state.repo.tracked {
			if ends[unsafe.StringData(name[len(name)-1:])] {
				shared++
			}
		}
		want := len(state.Files) - 1 // all but new.nix
		if filepath.Separator != '/' {
			want = 1 // git spells the others with another separator
		}
		if filepath.Base(root) == "link" {
			want = 0 // no path below link has ws in it
		}
		if shared != want {
			t.Errorf("%s: %d tracked names share the text of a file, want %d", root, shared, want)
		}
	}
}
