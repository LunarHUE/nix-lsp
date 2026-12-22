package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// These tests run inside synctest bubbles. The clock is fake, synctest.Wait
// returns when nothing can move any more, and a bubble fails if a goroutine
// outlives it, so every test also checks that Close leaves none behind.

// client records what a client would show.
type client struct {
	mu    sync.Mutex
	shown map[string]publishDiagnosticsParams
	count map[string]int
	bad   []string
}

func (c *client) publish(_ context.Context, params publishDiagnosticsParams) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if params.Diagnostics == nil {
		c.bad = append(c.bad, "null diagnostics for "+params.URI)
	}
	c.shown[params.URI] = params
	c.count[params.URI]++
}

// messages returns the visible diagnostics of every URI that has any, as text.
func (c *client) messages() map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string][]string)
	for uri, params := range c.shown {
		for _, d := range params.Diagnostics {
			out[uri] = append(out[uri], fmt.Sprintf("%d:%d %s", d.Range.Start.Line, d.Range.Start.Character, d.Message))
		}
		slices.Sort(out[uri])
	}
	return out
}

func (c *client) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for _, n := range c.count {
		total += n
	}
	return total
}

// rig is a Session on the real desired function, a real Keeper and a temporary
// directory. hook, if set, runs at named points of every compute.
type rig struct {
	*client
	t       *testing.T
	root    string
	session *Session
	keeper  *project.Keeper
	hook    func(stage, path string)
	changed func(project.Change) // runs before a change reaches the session
}

// hookedKeeper runs the rig's hook around Track.
type hookedKeeper struct {
	*project.Keeper
	r *rig
}

func (k hookedKeeper) Track(source string, refs []imports.Ref) []imports.Import {
	k.r.hook("before track", source)
	defer k.r.hook("after track", source)
	return k.Keeper.Track(source, refs)
}

func newRig(t *testing.T, root string) *rig {
	r := &rig{
		t:       t,
		root:    root,
		client:  &client{shown: make(map[string]publishDiagnosticsParams), count: make(map[string]int)},
		hook:    func(string, string) {},
		changed: func(project.Change) {},
	}
	r.keeper = project.NewKeeper(func(change project.Change) {
		r.changed(change)
		r.session.Update(func(next *Snapshot) []string {
			next.Disk = change.State
			return append(change.Affected, change.Removed...)
		})
	})
	r.session = NewSession(func(ctx context.Context, snap *Snapshot, path string) (Result, error) {
		r.hook("claimed", path)
		result, err := desired(ctx, hookedKeeper{r.keeper, r}, nil, snap, path)
		r.hook("computed", path)
		return result, err
	}, func(ctx context.Context, params publishDiagnosticsParams) {
		r.hook("publishing", params.URI)
		r.client.publish(ctx, params)
	})
	t.Cleanup(func() {
		for _, bad := range r.bad {
			t.Error(bad)
		}
	})
	return r
}

func (r *rig) path(name string) string { return filepath.Join(r.root, filepath.FromSlash(name)) }
func (r *rig) uri(name string) string  { return mustURI(r.t, r.path(name)) }

// write changes the disk without telling anyone.
func (r *rig) write(name, content string) { r.t.Helper(); writeFile(r.t, r.path(name), content) }

// scan tells the Keeper about the named files and waits until the session knows.
// The first scan discovers the workspace.
func (r *rig) scan(names ...string) {
	r.t.Helper()
	r.touch(names...)
	if err := r.keeper.WaitIdle(context.Background()); err != nil {
		r.t.Error(err)
	}
}

func (r *rig) touch(names ...string) {
	if r.keeper.State() == nil {
		r.keeper.Start(r.root)
	}
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = r.path(name)
	}
	r.keeper.Touch(paths...)
}

// git runs git in the workspace.
func (r *rig) git(args ...string) {
	r.t.Helper()
	command := exec.Command("git", append([]string{"-C", r.root}, args...)...)
	if out, err := command.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r *rig) open(name string, version int, text string) { r.openAs(r.uri(name), name, version, text) }

func (r *rig) openAs(uri, name string, version int, text string) {
	doc := &Document{URI: uri, Version: &version, File: facts.NewFile([]byte(text))}
	r.session.Update(func(next *Snapshot) []string { next.Open[r.path(name)] = doc; return nil })
}

func (r *rig) close(name string) {
	r.session.Update(func(next *Snapshot) []string { delete(next.Open, r.path(name)); return nil })
}

// settle lets every debounce end and all work finish.
func (r *rig) settle() {
	synctest.Wait()
	time.Sleep(editDebounce) // the bubble's fake clock
	synctest.Wait()
}

func (r *rig) stop() {
	r.t.Helper()
	r.keeper.Close()
	if err := r.session.Close(r.t.Context()); err != nil {
		r.t.Errorf("Close() error = %v", err)
	}
}

func (r *rig) wantMessage(name, text string) {
	r.t.Helper()
	if got := strings.Join(r.messages()[r.uri(name)], "\n"); !strings.Contains(got, text) || text == "" && got != "" {
		r.t.Errorf("%s shows %q, want %q", name, got, text)
	}
}

// wantFresh checks that the client shows what a new session would, given the
// same disk, buffers and datasets.
func (r *rig) wantFresh(context string) {
	r.t.Helper()
	snap := r.session.Snapshot()
	fresh := newRig(r.t, r.root)
	fresh.session.Update(func(next *Snapshot) []string {
		*next = *snap
		next.Disk = nil
		next.Open = map[string]*Document{} // without what the checks kept
		for path, doc := range snap.Open {
			next.Open[path] = &Document{URI: doc.URI, Version: doc.Version, File: doc.File}
		}
		return nil
	})
	fresh.scan()
	fresh.settle()
	fresh.stop()
	if got, want := r.messages(), fresh.messages(); !reflect.DeepEqual(got, want) {
		r.t.Fatalf("%s: client shows\n%v\nwant, as a fresh session does,\n%v", context, got, want)
	}
	for _, doc := range snap.Open {
		if got := r.shown[doc.URI]; len(got.Diagnostics) > 0 && (got.Version == nil || *got.Version != *doc.Version) {
			r.t.Fatalf("%s: %s shows version %v, want %d", context, doc.URI, got.Version, *doc.Version)
		}
	}
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

// The parsers are made at the first parse. A bubble that made them would keep
// their channel to itself.
func init() { _, _ = syntax.Parse(nil) }

func bubble(t *testing.T, f func(t *testing.T, r *rig)) {
	t.Helper()
	root := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, root)
		f(t, r)
		r.stop()
	})
}

const brokenNix = "{ x = ; }"

func TestBurstPublishesEveryFile(t *testing.T) {
	const files = 2000
	synctest.Test(t, func(t *testing.T) {
		c := &client{shown: make(map[string]publishDiagnosticsParams), count: make(map[string]int)}
		var running, peak atomic.Int32
		session := NewSession(func(_ context.Context, snap *Snapshot, path string) (Result, error) {
			peak.Store(max(peak.Load(), running.Add(1)))
			defer running.Add(-1)
			return withMessage(address(snap, path), "x"), nil
		}, c.publish)
		var paths []string
		for i := range files {
			paths = append(paths, fmt.Sprintf("/w/%d.nix", i))
		}
		for _, path := range paths {
			session.Update(func(*Snapshot) []string { return []string{path} })
		}
		session.Update(func(*Snapshot) []string { return paths })
		synctest.Wait()
		if got := len(c.messages()); got != files {
			t.Errorf("%d files published, want %d", got, files)
		}
		if int(peak.Load()) > maxBackground {
			t.Errorf("%d closed files computed at once, want at most %d", peak.Load(), maxBackground)
		}
		if err := session.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

func withMessage(result Result, message string) Result {
	result.Diagnostics = append(result.Diagnostics, syntax.Diagnostic{Message: message})
	return result
}

// The first compute ignores cancellation and finishes long after the edit.
func TestOlderResultCannotWin(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		slow, once := make(chan struct{}), sync.Once{}
		r.hook = func(stage, _ string) {
			if stage == "computed" {
				once.Do(func() { <-slow })
			}
		}
		r.open("a.nix", 1, brokenNix)
		synctest.Wait()
		r.open("a.nix", 2, "{ y = ; z = ; }")
		r.settle()
		if r.total() != 0 {
			t.Error("published while the first owner still held the path")
		}
		close(slow)
		r.settle()
		if r.total() != 1 {
			t.Errorf("%d publishes, want only version 2", r.total())
		}
		r.wantFresh("after the edit")
	})
}

// slowed makes every compute of a file whose text has the word slow last as long as
// the result says.
func (r *rig) slowed(by time.Duration) *atomic.Int64 {
	var cost atomic.Int64
	cost.Store(int64(by))
	r.hook = func(stage, path string) {
		if doc := r.session.Snapshot().Open[path]; stage == "claimed" && doc != nil && bytes.Contains(doc.File.Content(), []byte("slow")) {
			time.Sleep(time.Duration(cost.Load()))
		}
	}
	return &cost
}

func TestEditsOfSlowFilesAreDebounced(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		slow := r.slowed(editDebounce / 2)
		r.open("a.nix", 1, "{ slow = ; }")
		time.Sleep(editDebounce / 2)
		synctest.Wait()
		if r.total() != 1 {
			t.Fatalf("%d publishes after open, want 1 without delay", r.total())
		}
		for version := 2; version < 50; version++ {
			r.open("a.nix", version, "{ slow = ; z = ; }")
			time.Sleep(editDebounce / 2)
		}
		if r.total() != 1 {
			t.Errorf("%d publishes while typing, want none", r.total()-1)
		}
		r.settle()
		r.settle()
		if r.total() != 2 {
			t.Errorf("%d publishes after typing, want 1", r.total()-1)
		}
		slow.Store(0)
		r.wantFresh("after typing")
	})
}

// A file that is checked at once shows the diagnostics of an edit almost at once. An
// edit that comes before that still delays them.
func TestQuickFilesAreCheckedSoon(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.open("a.nix", 1, "{ y = ; }")
		synctest.Wait()
		for version := 2; version < 50; version++ {
			r.open("a.nix", version, brokenNix)
			time.Sleep(minDebounce / 2)
		}
		if r.total() != 1 {
			t.Errorf("%d publishes in a burst of edits, want none", r.total()-1)
		}
		time.Sleep(minDebounce / 2)
		synctest.Wait()
		if r.total() != 2 {
			t.Errorf("%d publishes after the burst, want 1", r.total()-1)
		}
		r.wantFresh("after the burst")
	})
}

// The delay follows the last check of each text. Work that was cut short or that found
// most of its answers ready does not make a slow file look quick.
func TestDebounceFollowsTheCost(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		const cost = 20 * time.Millisecond
		slow := r.slowed(cost)
		// after returns how long after an edit the diagnostics of text come.
		version := 0
		after := func(text string) time.Duration {
			version++
			start, before := time.Now(), r.total()
			for r.open("a.nix", version, text); r.total() == before && time.Since(start) < time.Second; {
				time.Sleep(time.Millisecond)
				synctest.Wait()
			}
			return time.Since(start).Round(time.Millisecond)
		}
		want := func(when string, got, want time.Duration) {
			t.Helper()
			if got < want || got > want+time.Millisecond {
				t.Errorf("%s: diagnostics after %v, want %v", when, got, want)
			}
		}
		want("open", after("{ slow = ; }"), cost)
		want("slow after slow", after("{ slow = ; a = 1; }"), costFactor*cost+cost)
		// The same text again, now without a delay in the compute.
		slow.Store(0)
		r.session.Update(func(*Snapshot) []string { return []string{r.path("a.nix")} })
		synctest.Wait()
		slow.Store(int64(cost))
		want("after a cheap repeat", after("{ slow = ; b = 1; }"), costFactor*cost+cost)
		// An edit soon after the start of a check cancels it.
		version++
		slow.Store(int64(time.Millisecond))
		r.open("a.nix", version, "{ slow = ; c = 1; }")
		time.Sleep(costFactor*cost + time.Millisecond/2)
		slow.Store(int64(cost))
		want("after a check that was cut short", after("{ slow = ; d = 1; }"), costFactor*cost+cost)
		want("quick after slow", after("{ e = ; }"), costFactor*cost)
		want("quick after quick", after("{ f = ; }"), minDebounce)
	})
}

// A quick file does not wait for the debounce of a slow one, nor the other way round.
func TestDebouncesOfTwoFiles(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.slowed(editDebounce)
		r.open("slow.nix", 1, "{ slow = ; }")
		r.open("quick.nix", 1, "{ a = ; }")
		r.settle()
		r.open("slow.nix", 2, "{ slow = ; b = ; }")
		r.open("quick.nix", 2, "{ a = ; b = ; }")
		time.Sleep(minDebounce)
		synctest.Wait()
		version := func(name string) int {
			r.mu.Lock()
			defer r.mu.Unlock()
			return *r.shown[r.uri(name)].Version
		}
		if version("quick.nix") != 2 || version("slow.nix") != 1 {
			t.Errorf("after the short debounce the client shows versions %d and %d, want 2 and 1", version("quick.nix"), version("slow.nix"))
		}
		r.settle()
		r.settle()
		if version("slow.nix") != 2 {
			t.Error("the slow file never got its check")
		}
	})
}

func TestURISpellingsShareOneDocument(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("a.nix", brokenNix)
		r.scan()
		r.settle()
		alias := strings.Replace(r.uri("a.nix"), "a.nix", "%61.nix", 1)
		r.openAs(alias, "a.nix", 1, brokenNix)
		r.settle()
		if got := r.messages(); len(got) != 1 || got[alias] == nil {
			t.Errorf("shown = %v, want only the client's spelling %s", got, alias)
		}
		r.close("a.nix")
		r.settle()
		r.wantFresh("after close")
	})
}

func TestCloseKeepsDiskDiagnostics(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("a.nix", brokenNix)
		r.scan()
		r.open("a.nix", 1, "{ }")
		r.settle()
		r.wantMessage("a.nix", "")
		r.close("a.nix")
		r.settle()
		r.wantMessage("a.nix", "syntax error")
		if r.shown[r.uri("a.nix")].Version != nil {
			t.Error("a closed file was published with a version")
		}
	})
}

func TestCloseOutsideWorkspaceClears(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.scan()
		r.open("../outside.nix", 1, brokenNix)
		r.settle()
		r.wantMessage("../outside.nix", "syntax error")
		r.close("../outside.nix")
		r.settle()
		r.wantMessage("../outside.nix", "")
	})
}

func TestDeletedFileClears(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("a.nix", brokenNix)
		r.scan()
		r.settle()
		r.wantMessage("a.nix", "syntax error")
		if err := os.Remove(r.path("a.nix")); err != nil {
			t.Fatal(err)
		}
		// The first event finds the file gone while the state still lists it.
		r.session.Update(func(*Snapshot) []string { return []string{r.path("a.nix")} })
		r.settle()
		r.wantMessage("a.nix", "")
		r.scan()
		r.settle()
		r.wantFresh("after delete")
	})
}

func TestUnopenedImporterRefreshes(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("a.nix", "import ./lib")
		r.scan()
		r.settle()
		r.wantMessage("a.nix", "missing import target ./lib")
		r.write("lib/default.nix", "{ }")
		r.scan("lib/default.nix")
		r.settle()
		r.wantMessage("a.nix", "")
	})
}

func TestFlakeLockChangeRefreshesFlake(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("flake.nix", `{ inputs.a.url = "github:a/a"; outputs = { a, ... }: { }; }`)
		r.write("flake.lock", `{"version":7,"root":"root","nodes":{"root":{"inputs":{}}}}`)
		r.scan()
		r.settle()
		r.wantMessage("flake.nix", "lock")
		if err := os.Remove(r.path("flake.lock")); err != nil {
			t.Fatal(err)
		}
		r.scan("flake.lock")
		r.settle()
		r.wantMessage("flake.nix", "")
	})
}

func TestDatasetLoadOrderIrrelevant(t *testing.T) {
	opts, pkgs := loadDatasets(t)
	const module = "{ config, pkgs, ... }: { networking.firewal.enable = true; x = pkgs.htoop; }"
	steps := map[string]func(*rig){
		"disk":     func(r *rig) { r.scan() },
		"options":  func(r *rig) { r.session.Update(func(n *Snapshot) []string { n.Options = opts; return nil }) },
		"packages": func(r *rig) { r.session.Update(func(n *Snapshot) []string { n.Packages = pkgs; return nil }) },
	}
	for _, order := range []string{"disk options packages", "packages options disk", "options disk packages"} {
		t.Run(order, func(t *testing.T) {
			bubble(t, func(t *testing.T, r *rig) {
				r.write("closed.nix", module)
				r.open("open.nix", 1, module)
				for _, step := range strings.Fields(order) {
					steps[step](r)
					r.settle()
				}
				for _, name := range []string{"closed.nix", "open.nix"} {
					r.wantMessage(name, "unknown option: networking.firewal")
					r.wantMessage(name, "unknown package: pkgs.htoop")
				}
				r.wantFresh(order)
			})
		})
	}
}

// Every background slot is held by a compute that ignores cancellation, and a
// refresh of another open file is waiting for one.
func TestEditedFileNeverWaitsForBackground(t *testing.T) {
	var open []string
	for i := range maxBackground + 1 {
		open = append(open, fmt.Sprintf("open%d.nix", i))
	}
	for name, others := range map[string][]string{
		"closed files": nil,
		// These hold every background slot, and one of them waits for a slot.
		"open files": open,
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T, r *rig) {
				for i := range maxBackground + 1 {
					r.write(fmt.Sprintf("%d.nix", i), brokenNix)
				}
				for _, other := range append(others, "a.nix") {
					r.open(other, 1, "{ }")
				}
				r.settle()
				release := make(chan struct{})
				held := 0
				r.hook = func(stage, path string) {
					if stage == "claimed" && path != r.path("a.nix") {
						r.mu.Lock()
						held++
						r.mu.Unlock()
						<-release
					}
				}
				r.scan()
				synctest.Wait()
				r.open("a.nix", 2, brokenNix)
				r.settle()
				r.wantMessage("a.nix", "syntax error")
				if held != maxBackground {
					t.Errorf("%d background computes are held, want %d", held, maxBackground)
				}
				close(release)
				r.settle()
				r.wantFresh("after release")
			})
		})
	}
}

func TestPanicStaysInItsFile(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	bubble(t, func(t *testing.T, r *rig) {
		r.write("bad.nix", brokenNix)
		r.write("good.nix", brokenNix)
		r.scan()
		r.settle()
		var computes atomic.Int32
		r.hook = func(stage, path string) {
			if stage == "claimed" && path == r.path("bad.nix") {
				computes.Add(1)
				panic("boom in one file")
			}
		}
		r.write("good.nix", "{ }")
		r.scan("bad.nix", "good.nix")
		r.settle()
		r.wantMessage("bad.nix", "")
		r.wantMessage("good.nix", "")
		r.scan("bad.nix")
		r.settle()
		if computes.Load() != 2 {
			t.Errorf("%d computes for 2 changes, want no retries", computes.Load())
		}
		if n := strings.Count(logged.String(), "boom in one file"); n != 1 || !strings.Contains(logged.String(), "session_test.go") {
			t.Errorf("panic logged %d times, want once with its stack:\n%s", n, logged.String())
		}
		r.hook = func(string, string) {}
		r.scan("bad.nix")
		r.settle()
		r.wantFresh("after the panic is gone")

		r.hook = func(stage, _ string) {
			if stage == "publishing" {
				panic("boom in publish")
			}
		}
		r.session.Go(func(context.Context) { panic("boom in background") })
		r.scan("bad.nix")
		r.settle()
		r.hook = func(string, string) {}
		r.scan("bad.nix")
		r.settle()
		r.wantFresh("after a panic in publish")
	})
}

func TestCloseIsBounded(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		release := make(chan struct{})
		r.hook = func(stage, _ string) {
			if stage == "computed" {
				<-release
			}
		}
		r.open("a.nix", 1, brokenNix)
		r.session.Go(func(ctx context.Context) { <-ctx.Done() })
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := r.session.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Close() with a stuck compute = %v, want DeadlineExceeded", err)
		}
		r.open("a.nix", 2, brokenNix)
		r.session.Go(func(context.Context) { t.Error("Go ran after Close") })
		close(release)
		r.settle()
		if r.total() != 0 {
			t.Error("published after Close")
		}
	})
}

func TestCancelledComputeIsAnError(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		opts, _ := loadDatasets(t)
		r.open("a.nix", 1, "{ config, ... }: { networking = { x = ; }; }")
		r.settle()
		snap := *r.session.Snapshot()
		snap.Options = opts
		ctx, cancel := context.WithCancel(t.Context())
		r.hook = func(string, string) { cancel() } // the last point desired hands out
		result, err := desired(ctx, hookedKeeper{r.keeper, r}, nil, &snap, r.path("a.nix"))
		if !errors.Is(err, context.Canceled) {
			t.Errorf("desired() = %v, %v, want context.Canceled", result, err)
		}
	})
}

// The Keeper forgets sources outside the workspace unless they are open, and
// does not report the removal of an open file.
func TestKeeperKnowsOpenFiles(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		r.write("a.nix", brokenNix)
		r.scan()
		out := "../" + filepath.Base(r.root) + "-out.nix"
		r.open(out, 1, "import ./"+filepath.Base(r.root)+"/b.nix")
		r.open("a.nix", 1, "{ }")
		r.settle()
		r.wantMessage(out, "missing import target")
		r.scan() // forgets closed outsiders
		r.write("b.nix", "{ }")
		r.scan("b.nix")
		r.settle()
		r.wantMessage(out, "")
		r.close("a.nix")
		r.settle()
		r.wantMessage("a.nix", "syntax error")
		_ = os.Remove(r.path("a.nix"))
		r.scan("a.nix")
		r.settle()
		r.wantFresh("after a closed file is deleted")
	})
}

// Notify blocks until initialize is answered, and until then nothing but the
// end of the session may stop it.
func TestBlockedPublishStopsAtClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := NewSession(func(_ context.Context, snap *Snapshot, path string) (Result, error) {
			return withMessage(address(snap, path), "x"), nil
		}, func(ctx context.Context, _ publishDiagnosticsParams) { <-ctx.Done() })
		for version := range 3 {
			doc := &Document{Version: &version, File: facts.NewFile(nil)}
			session.Update(func(next *Snapshot) []string { next.Open["/w/a.nix"] = doc; return nil })
			synctest.Wait()
		}
		if err := session.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

// during runs event at stage of the first compute of a.nix and waits until the
// Keeper has installed the result. The session learns of the change only after
// that compute has published.
func (r *rig) during(stage string, event func()) (change project.Change) {
	r.t.Helper()
	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.hook = func(at, path string) {
		if at == stage && (path == r.path("a.nix") || path == r.uri("a.nix")) {
			once.Do(func() {
				r.changed = func(c project.Change) { change = c; close(arrived); <-release }
				event()
				<-arrived
			})
		}
	}
	r.keeper.Start(r.root) // not scan, which would wait for the change held above
	r.settle()
	select {
	case <-arrived:
	default:
		r.t.Fatal("stage never reached")
	}
	r.changed = func(project.Change) {}
	close(release)
	r.settle()
	return change
}

func TestKeeperChangeDuringCompute(t *testing.T) {
	for _, stage := range []string{"claimed", "before track", "after track", "computed", "publishing"} {
		t.Run(stage, func(t *testing.T) {
			bubble(t, func(t *testing.T, r *rig) {
				r.write("a.nix", "import ./b.nix")
				r.during(stage, func() { r.write("b.nix", "{ }"); r.touch("b.nix") })
				r.wantMessage("a.nix", "")
				r.wantFresh(stage)
			})
		})
	}
}

// The Keeper does not know a source before its first Track, so a change that
// lands just before that does not name it.
func TestStateChangeBeforeFirstTrack(t *testing.T) {
	needGit(t)
	bubble(t, func(t *testing.T, r *rig) {
		r.git("init", "-q")
		r.write("flake.nix", "{ }")
		r.write("a.nix", "import ./b.nix")
		r.write("b.nix", "{ }")
		r.git("add", ".")
		change := r.during("before track", func() { r.git("rm", "-q", "--cached", "b.nix"); r.touch("b.nix") })
		if slices.Contains(change.Affected, r.path("a.nix")) {
			t.Error("the change names a.nix, so this test proves nothing")
		}
		r.wantMessage("a.nix", "not git-tracked")
		r.wantFresh("after b.nix leaves the index")
	})
}

// entries returns how many paths the session remembers.
func (r *rig) entries() int {
	r.session.mu.Lock()
	defer r.session.mu.Unlock()
	return len(r.session.items)
}

// queued reports whether the session still holds a queue.
func (r *rig) queued() bool {
	r.session.mu.Lock()
	defer r.session.mu.Unlock()
	return r.session.queue != nil
}

// A closed file that never had diagnostics costs no publish and no memory, and a
// file whose diagnostics are gone is cleared once and then forgotten.
func TestCleanFilesLeaveNothing(t *testing.T) {
	bubble(t, func(t *testing.T, r *rig) {
		for i := range 50 {
			r.write(fmt.Sprintf("%d.nix", i), "{ }")
		}
		r.write("bad.nix", brokenNix)
		r.scan()
		r.open("0.nix", 1, "{ }")
		if r.session.Pending() == 0 {
			t.Error("Pending() = 0 before any compute")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := r.session.WaitIdle(ctx); err != nil {
			t.Error(err)
		}
		// The open file has an entry for the time that its check took.
		if r.total() != 1 || r.entries() != 2 || r.session.Pending() != 0 {
			t.Errorf("%d publishes, %d entries, %d pending, want 1, 2 and 0",
				r.total(), r.entries(), r.session.Pending())
		}
		for range 2 {
			r.write("bad.nix", "{ }")
			r.scan("bad.nix")
			r.settle()
		}
		r.close("0.nix")
		r.settle()
		if r.total() != 2 || r.entries() != 0 || r.queued() {
			t.Errorf("%d publishes, %d entries, want 2 and none", r.total(), r.entries())
		}
	})
}

// Every event lands at every stage of a compute for the same path.
func TestInterleavings(t *testing.T) {
	events := map[string]func(*rig){
		"edit":   func(r *rig) { r.open("a.nix", 9, "{ y = ; }") },
		"close":  func(r *rig) { r.close("a.nix") },
		"reopen": func(r *rig) { r.close("a.nix"); r.open("a.nix", 1, "{ }") },
		"write":  func(r *rig) { r.write("a.nix", "import ./gone.nix"); r.scan("a.nix") },
		"delete": func(r *rig) { _ = os.Remove(r.path("a.nix")); r.scan("a.nix") },
		"import": func(r *rig) { r.write("b.nix", "{ }"); r.scan("b.nix") },
		"flake":  func(r *rig) { r.write("flake.nix", "{ }"); r.scan("flake.nix") },
		"stop":   nil,
	}
	for name, event := range events {
		for _, stage := range []string{"claimed", "before track", "after track", "computed", "publishing"} {
			for _, opened := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/open=%t", name, stage, opened), func(t *testing.T) {
					bubble(t, func(t *testing.T, r *rig) {
						r.write("a.nix", "[ (import ./b.nix) (import ./c.nix) ]")
						reached, release := make(chan struct{}), make(chan struct{})
						var once sync.Once
						r.hook = func(at, path string) {
							if at == stage && (path == r.path("a.nix") || path == r.uri("a.nix")) {
								once.Do(func() { close(reached); <-release })
							}
						}
						if opened {
							r.open("a.nix", 1, "import ./b.nix")
						}
						r.scan()
						<-reached
						if event == nil {
							published := r.total()
							done := make(chan error, 1)
							go func() { done <- r.session.Close(context.Background()) }()
							synctest.Wait()
							close(release)
							if err := <-done; err != nil {
								t.Errorf("Close() error = %v", err)
							}
							if r.total() > published && stage != "publishing" {
								t.Error("published after Close was called")
							}
							return
						}
						event(r) // must return although the owner is stuck
						close(release)
						r.settle()
						r.wantFresh("end")
					})
				})
			}
		}
	}
}

func TestRandomEventsMatchFreshSession(t *testing.T) {
	opts, pkgs := loadDatasets(t)
	// Raise this after a change to the session. A seed takes about 0.2 s, most of it
	// spent starting git.
	const seeds = 15
	for seed := range uint64(seeds) {
		root := t.TempDir()
		synctest.Test(t, func(t *testing.T) { randomEvents(t, seed, root, opts, pkgs) })
	}
}

func randomEvents(t *testing.T, seed uint64, root string, opts *dataset.Snapshot[*options.Index], pkgs *dataset.Snapshot[*packages.Index]) {
	rng := rand.New(rand.NewPCG(seed, 0))
	r := newRig(t, root)
	defer r.stop()
	names := []string{"a.nix", "b.nix", "lib/default.nix", "flake.nix", "../out.nix"}
	texts := []string{
		"{ }", brokenNix, "let unused = 1; in 2", "import ./b.nix", "[ (import ./lib) (import ./a.nix) ]",
		"import ../a.nix", "{ config, pkgs, ... }: { networking.firewal.enable = true; x = pkgs.htoop; }",
		`{ inputs.a.url = "github:a/a"; outputs = { a, ... }: { }; }`,
	}
	_, err := exec.LookPath("git")
	repo := err == nil && seed%20 == 0 // git makes every refresh much slower
	if repo {
		r.git("init", "-q")
	}
	version := 0
	for step := range 80 {
		name, text := names[rng.IntN(len(names))], texts[rng.IntN(len(texts))]
		inside := !strings.HasPrefix(name, "..")
		version++
		switch rng.IntN(12) {
		case 0, 1, 2:
			r.open(name, version, text)
		case 3:
			alias := strings.Replace(r.uri(name), ".nix", "%2Enix", 1)
			r.openAs(alias, name, version, text)
		case 4, 5:
			r.close(name)
		case 6:
			if inside {
				r.write(name, text)
				r.scan(name)
			}
		case 7:
			if inside {
				_ = os.Remove(r.path(name))
				r.scan(name)
			}
		case 8:
			if repo && inside {
				if _, err := os.Stat(r.path(name)); err == nil {
					r.git("add", name)
					r.scan()
				}
			}
		case 9:
			r.write("flake.lock", []string{"", `{"version":7,"root":"root","nodes":{"root":{"inputs":{}}}}`}[rng.IntN(2)])
			r.scan("flake.lock")
		case 10:
			r.session.Update(func(next *Snapshot) []string {
				if rng.IntN(2) == 0 {
					next.Options = opts
				} else {
					next.Packages = pkgs
				}
				return nil
			})
		case 11:
			time.Sleep(time.Duration(rng.IntN(300)) * time.Millisecond)
		}
		if rng.IntN(3) == 0 {
			synctest.Wait()
		}
		if step%40 == 39 {
			r.scan()
			r.settle()
			r.wantFresh(fmt.Sprintf("seed %d, step %d", seed, step))
		}
	}
}

func loadDatasets(t *testing.T) (*dataset.Snapshot[*options.Index], *dataset.Snapshot[*packages.Index]) {
	t.Helper()
	optionsFile, err := os.Open(optionsFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer optionsFile.Close()
	opts, err := options.Parse(optionsFile)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(packagesFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pkgs, err := packages.ParseStream(file)
	if err != nil {
		t.Fatal(err)
	}
	id := dataset.ID{Channel: "nixos-unstable", Exact: true}
	return &dataset.Snapshot[*options.Index]{ID: id, Index: opts}, &dataset.Snapshot[*packages.Index]{ID: id, Index: pkgs}
}
