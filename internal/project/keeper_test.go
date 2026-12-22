package project

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

// changeLog collects the Changes a Keeper reports.
type changeLog struct {
	mu      sync.Mutex
	changes []Change
}

func (l *changeLog) add(change Change) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.changes = append(l.changes, change)
}

// take returns the affected and removed base names since the last call.
func (l *changeLog) take() (affected, removed string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var a, r []string
	for _, change := range l.changes {
		for _, path := range change.Affected {
			a = append(a, filepath.Base(path))
		}
		for _, path := range change.Removed {
			r = append(r, filepath.Base(path))
		}
	}
	l.changes = nil
	return strings.Join(a, " "), strings.Join(r, " ")
}

func (l *changeLog) expect(t *testing.T, step, affected, removed string) {
	t.Helper()
	if a, r := l.take(); a != affected || r != removed {
		t.Errorf("%s: affected %q removed %q, want %q and %q", step, a, r, affected, removed)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
	}
}

// gateGit makes "git ls-files" announce itself by creating started and wait
// until open exists.
func gateGit(t *testing.T) (started, open string) {
	dir := t.TempDir()
	started, open = filepath.Join(dir, "started"), filepath.Join(dir, "open")
	fakeGit(t, `case "$*" in ls-files*)
  "$GIT" "$@" || exit
  : > `+started+`
  while ! [ -e `+open+` ]; do sleep 0.01; done
  exit;;
esac
exec "$GIT" "$@"`)
	return started, open
}

func TestChangeListsAffectedFiles(t *testing.T) {
	needGit(t)
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", "b.nix", "{}", "d/c.nix", "{}")
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.expect(t, "start", "a.nix b.nix c.nix flake.nix", "")

	a, b, flake := filepath.Join(root, "a.nix"), filepath.Join(root, "b.nix"), filepath.Join(root, "flake.nix")
	keeper.Track(a, refs("./new.nix"))
	keeper.Track(b, refs("./d/c.nix"))
	step := func(name, affected, removed string, touch ...string) {
		t.Helper()
		keeper.Touch(touch...)
		waitIdle(t, keeper)
		log.expect(t, name, affected, removed)
	}
	step("nothing changed", "", "")
	step("touched", "b.nix", "", b)
	tree(t, root, "new.nix", "{}")
	step("import created", "a.nix new.nix", "")
	runGit(t, root, "add", "new.nix")
	step("import staged", "a.nix", "")

	// A build makes made.nix from this template, so its absence is no mistake.
	keeper.Track(b, refs("./made.nix"))
	tree(t, root, "made.nix.in", "{}")
	step("template created", "b.nix", "", filepath.Join(root, "made.nix.in"))
	if target := keeper.Resolve(b, refs("./made.nix"))[0].Target; target.Exists != imports.Missing || !target.Generated {
		t.Errorf("target = %+v, want a missing one that is generated", target)
	}
	keeper.Track(b, refs("./d/c.nix"))
	remove(t, filepath.Join(root, "d"))
	step("directory deleted", "b.nix", "c.nix", filepath.Join(root, "d"))
	writeFile(t, filepath.Join(root, "flake.lock"), "{}")
	step("lock written", "flake.nix", "", filepath.Join(root, "flake.lock"))

	// An open file that is deleted still has a buffer to diagnose.
	keeper.SetOpen(b, true)
	remove(t, b)
	step("open file deleted", "", "")
	tree(t, root, "d/c.nix", "{}")
	step("its import returns", "b.nix c.nix", "")
	keeper.SetOpen(b, false)
	step("closed", "", "")
	remove(t, filepath.Join(root, "d"))
	step("closed and gone", "", "c.nix")

	// Losing the flake changes what an untracked import means everywhere.
	remove(t, flake)
	step("flake deleted", "a.nix new.nix", "flake.nix", flake)
}

func TestPollWithoutEvents(t *testing.T) {
	needGit(t)
	root := tree(t, t.TempDir(), "flake.nix", "{}", "a.nix", "{}", "x.nix", "{}")
	outside := tree(t, t.TempDir(), "o.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	a, o := filepath.Join(root, "a.nix"), filepath.Join(outside, "o.nix")
	keeper.Track(a, refs("./x.nix", "./gone.nix"))
	keeper.Track(o, refs("./gone.nix"))
	keeper.SetOpen(a, true)
	keeper.SetOpen(o, true)
	log.take()
	step := func(name, affected string) {
		t.Helper()
		keeper.Poll()
		waitIdle(t, keeper)
		log.expect(t, name, affected, "")
	}
	step("nothing changed", "")
	runGit(t, root, "init", "-q")
	step("git init", "a.nix")
	runGit(t, root, "add", "x.nix")
	step("git add", "a.nix")
	tree(t, root, "gone.nix", "{}")
	step("import created", "a.nix gone.nix")
	tree(t, outside, "gone.nix", "{}")
	step("import outside the root created", "o.nix")
	writeFile(t, filepath.Join(root, "flake.lock"), "{}")
	step("lock written", "flake.nix")
}

func TestTickerPolls(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}")
	changed := make(chan Change, 100)
	keeper := newKeeper(func(change Change) { changed <- change }, 5*time.Millisecond)
	defer keeper.Close()
	keeper.Start(root)
	<-changed
	writeFile(t, filepath.Join(root, "flake.lock"), "{}")
	select {
	case <-changed:
	case <-time.After(20 * time.Second):
		t.Fatal("the ticker never noticed a new lock")
	}
}

// Without a folder there is no root, but open files still get answers.
func TestNoFolder(t *testing.T) {
	root := tree(t, t.TempDir(), "a.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, "", log.add)
	a := filepath.Join(root, "a.nix")
	keeper.SetOpen(a, true)
	if got := describe(keeper.Track(a, refs("./x.nix"))[0].Target); got != "missing" {
		t.Fatalf("target is %s, want missing", got)
	}
	tree(t, root, "x.nix", "{}")
	keeper.Poll()
	waitIdle(t, keeper)
	log.expect(t, "import created", "a.nix", "")
}

func TestRootReturnsAfterFlakeRestore(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "sub/flake.nix", "{}", "sub/a.nix", "{}")
	sub := filepath.Join(root, "sub")
	flake := filepath.Join(sub, "flake.nix")
	keeper := startKeeper(t, sub, nil)
	for _, step := range []struct {
		change func()
		want   string
	}{
		{func() { remove(t, flake) }, root},
		{func() { writeFile(t, flake, "{}") }, sub},
	} {
		step.change()
		keeper.Touch(flake)
		waitIdle(t, keeper)
		if got := keeper.State().Root; got != step.want {
			t.Fatalf("root = %s, want %s", got, step.want)
		}
	}
}

// A change reported after a refresh has read the disk, but before it is done,
// must lead to another refresh.
func TestTouchDuringDiscovery(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	started, open := gateGit(t)
	keeper := newKeeper(nil, time.Hour)
	defer keeper.Close()
	keeper.Start(root)
	waitFile(t, started)
	late := filepath.Join(root, "late.nix")
	writeFile(t, late, "{}")
	keeper.Touch(late)
	writeFile(t, open, "")
	waitIdle(t, keeper)
	if !keeper.State().hasFile(late) {
		t.Fatal("a file touched during discovery is missing")
	}
}

// An answer computed from the old State while a refresh runs must be corrected
// by that refresh.
func TestTrackDuringRefresh(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a.nix", "{}")
	tree(t, root, "x.nix", "{}")
	var log changeLog
	keeper := startKeeper(t, root, log.add)
	log.take()
	runGit(t, root, "add", "x.nix")
	started, open := gateGit(t)
	keeper.Touch()
	waitFile(t, started)
	a := filepath.Join(root, "a.nix")
	if got := describe(keeper.Track(a, refs("./x.nix"))[0].Target); got != "untracked" {
		t.Fatalf("target is %s during the refresh, want untracked", got)
	}
	writeFile(t, open, "")
	waitIdle(t, keeper)
	log.expect(t, "refresh", "a.nix", "")
	checkTargets(t, keeper, a, map[string]string{"./x.nix": "tracked"})
}

func TestRefreshSerialized(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	trace := filepath.Join(t.TempDir(), "trace")
	fakeGit(t, `echo begin >> `+trace+`; sleep 0.02; "$GIT" "$@"; code=$?; echo end >> `+trace+`; exit $code`)
	keeper := startKeeper(t, root, nil)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				keeper.Touch(root)
			}
		})
	}
	group.Wait()
	waitIdle(t, keeper)
	out, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(out))
	for i, line := range lines {
		if want := []string{"begin", "end"}[i%2]; line != want {
			t.Fatalf("git commands overlap: %v", lines)
		}
	}
	if len(lines) > 60 {
		t.Errorf("400 touches ran %d git commands, want them merged", len(lines)/2)
	}
}

func TestFailedRefreshKeepsState(t *testing.T) {
	needNonRoot(t)
	root := tree(t, t.TempDir(), "sub/flake.nix", "{}", "sub/a.nix", "{}")
	sub := filepath.Join(root, "sub")
	a := filepath.Join(sub, "a.nix")
	var log changeLog
	keeper := startKeeper(t, sub, log.add)
	log.take()
	before := keeper.State()
	chmod(t, sub, 0)
	keeper.Touch(a)
	waitIdle(t, keeper)
	if keeper.State() != before {
		t.Fatal("a failed refresh replaced the state")
	}
	chmod(t, sub, 0o755)
	keeper.Poll()
	waitIdle(t, keeper)
	log.expect(t, "retry", "a.nix", "")
}

func TestCloseEndsWaits(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}")
	tree(t, root, "new.nix", "{}")
	before := runtime.NumGoroutine()
	keeper := newKeeper(nil, time.Millisecond)
	keeper.Start(root)
	waitIdle(t, keeper)

	started, _ := gateGit(t) // never opened
	keeper.Touch()
	waitFile(t, started)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := keeper.WaitIdle(canceled); err != context.Canceled {
		t.Errorf("WaitIdle() error = %v, want %v", err, context.Canceled)
	}
	waited := make(chan error)
	go func() { waited <- keeper.WaitIdle(context.Background()) }()

	began := time.Now()
	keeper.Close()
	keeper.Close()
	<-waited
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Close() took %v", took)
	}
	keeper.Touch(root)
	keeper.Poll()
	if err := keeper.WaitIdle(context.Background()); err == nil {
		t.Error("WaitIdle() after Close with a refresh wanted error = nil")
	}
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines after Close, %d before", runtime.NumGoroutine(), before)
		}
	}
}

func TestRegularTargets(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a.patch", "", "dir/default.nix", "{}", "unread", "")
	if err := os.Symlink("a.patch", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	keeper := startKeeper(t, root, nil)
	source := filepath.Join(root, "flake.nix")
	want := []bool{true, false, false, false}
	for i, target := range keeper.Track(source, refs("./a.patch", "./link", "./dir", "./gone")) {
		if target.Regular != want[i] {
			t.Errorf("%s: Regular = %v, want %v", target.Literal, target.Regular, want[i])
		}
	}
	for name, want := range map[string]bool{"a.patch": true, "link": false, "dir/default.nix": false, "gone": false, "unread": false} {
		if got := keeper.Refers(filepath.Join(root, name)); got != want {
			t.Errorf("Refers(%s) = %v, want %v", name, got, want)
		}
	}
	keeper.Track(source, nil)
	if keeper.Refers(filepath.Join(root, "a.patch")) {
		t.Error("Refers() = true after the reference is gone")
	}
}

func TestRegularFollowsTheFile(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a.patch", "", "b.patch", "")
	changes := make(chan Change, 10)
	keeper := startKeeper(t, root, func(c Change) { changes <- c })
	source, patch := filepath.Join(root, "flake.nix"), filepath.Join(root, "a.patch")
	keeper.Track(source, refs("./a.patch"))
	for len(changes) > 0 {
		<-changes
	}
	for _, linked := range []bool{true, false, true} {
		remove(t, patch)
		if linked {
			if err := os.Symlink("b.patch", patch); err != nil {
				t.Fatal(err)
			}
		} else {
			writeFile(t, patch, "")
		}
		keeper.Touch(patch)
		waitIdle(t, keeper)
		if keeper.Refers(patch) == linked {
			t.Errorf("a link: %v, Refers() = %v", linked, linked)
		}
		if change := <-changes; !slices.Contains(change.Affected, source) {
			t.Errorf("a link: %v, affected %v", linked, change.Affected)
		}
	}
}

func TestTrackMatchesResolve(t *testing.T) {
	root := repoFixture(t, "flake.nix", "{}", "a/default.nix", "{}")
	keeper := startKeeper(t, root, nil)
	source := filepath.Join(root, "flake.nix")
	tracked, resolved := keeper.Track(source, refs("./a", "./b")), keeper.Resolve(source, refs("./a", "./b"))
	if !slices.Equal(tracked, resolved) {
		t.Fatalf("Track() = %+v, Resolve() = %+v", tracked, resolved)
	}
	if want := (imports.Target{Path: filepath.Join(root, "a", "default.nix"), Exists: imports.Present, Git: imports.Tracked, ViaDefault: true}); resolved[0].Target != want {
		t.Fatalf("target = %+v, want %+v", resolved[0].Target, want)
	}
}
