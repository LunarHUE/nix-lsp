package project

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// modelRefs is what every file in the model imports. With one import list for
// all files, a lost event never hides an edit the Keeper could not know about.
var modelRefs = refs("./a.nix", "./b.nix", "../a.nix", "./d", "./d/b.nix", "./ln", "./ln/a.nix", "../nested/a.nix", "./flake.lock")

// modelClient does what the server will do: it keeps one answer per file and
// computes it again only when the Keeper says so.
type modelClient struct {
	keeper *Keeper
	mu     sync.Mutex
	view   map[string]string
}

func newModelClient(t *testing.T, start string, open []string) *modelClient {
	client := &modelClient{view: map[string]string{}}
	ready := make(chan struct{})
	client.keeper = newKeeper(func(change Change) {
		<-ready
		for _, path := range change.Affected {
			client.compute(path)
		}
		client.mu.Lock()
		defer client.mu.Unlock()
		for _, path := range change.Removed {
			delete(client.view, path)
		}
	}, time.Hour)
	close(ready)
	t.Cleanup(client.keeper.Close)
	for _, path := range open {
		client.keeper.SetOpen(path, true)
		client.compute(path)
	}
	client.keeper.Start(start)
	return client
}

func (c *modelClient) compute(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := c.keeper.Track(path, modelRefs)
	var out strings.Builder
	if state := c.keeper.State(); state != nil {
		fmt.Fprintf(&out, "flake=%v ", state.HasFlake)
		if rel, _ := state.Rel(path); rel == "flake.nix" {
			fmt.Fprintf(&out, "lock=%s ", state.Lock)
		}
	}
	for _, target := range found {
		fmt.Fprintf(&out, "%s->%s:%s ", target.Literal, target.Path, describe(target.Target))
	}
	// The file may be closed and gone since the change that listed it.
	c.keeper.mu.Lock()
	wanted := c.keeper.open[path] || c.keeper.state == nil || c.keeper.state.hasFile(path)
	c.keeper.mu.Unlock()
	if wanted {
		c.view[path] = out.String()
	} else {
		delete(c.view, path)
	}
}

func (c *modelClient) snapshot() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.view)
}

// TestKeeperModel applies random file and git operations, loses, repeats and
// reorders their events, and compares the Keeper with one started afresh.
// Set KEEPER_SEED to repeat one failing run.
func TestKeeperModel(t *testing.T) {
	needGit(t)
	seeds := []uint64{1, 2, 3, uint64(time.Now().UnixNano())}
	if value := os.Getenv("KEEPER_SEED"); value != "" {
		seed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seeds = []uint64{seed}
	}
	for i, seed := range seeds {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			runModel(t, seed)
		})
	}
}

func runModel(t *testing.T, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 0))
	pick := func(from []string) string { return from[random.IntN(len(from))] }

	base := tree(t, t.TempDir(), "outer/ws/flake.nix", "{}", "outer/ws/a.nix", "{}", "outer/a.nix", "{}")
	outer := filepath.Join(base, "outer")
	alias := filepath.Join(base, "alias")
	symlink(t, "outer", alias)
	start := filepath.Join(pick([]string{outer, alias}), "ws")
	repoDir := pick([]string{outer, filepath.Join(outer, "ws")}) // where git init runs

	var history []string
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("KEEPER_SEED=%d\n%s\noperations:\n%s", seed, fmt.Sprintf(format, args...), strings.Join(history, "\n"))
	}
	defer func() {
		if t.Failed() {
			t.Logf("KEEPER_SEED=%d", seed)
		}
	}()

	dirs := []string{".", "d", "d/d", "nested", "ln"}
	names := []string{"a.nix", "b.nix", "default.nix"}
	openable := []string{
		filepath.Join(start, "a.nix"), filepath.Join(start, "flake.nix"), filepath.Join(start, "d", "b.nix"),
		filepath.Join(start, "ln", "a.nix"), filepath.Join(filepath.Dir(start), "a.nix"),
	}

	// operate changes the disk and returns the paths an editor would report.
	operate := func() []string {
		path := filepath.Join(start, pick(dirs), pick(names))
		if random.IntN(6) == 0 {
			path = filepath.Join(filepath.Dir(start), "a.nix")
		}
		run := func(name string, err error) {
			history = append(history, fmt.Sprintf("%s: %v", name, err))
		}
		gitRun := func(args ...string) {
			cmd := exec.Command("git", args...)
			cmd.Dir = repoDir
			_, err := cmd.CombinedOutput() // many random commands are meant to fail
			run("git "+strings.Join(args, " "), err)
		}
		rel, _ := relTo(repoDir, filepath.Join(outer, strings.TrimPrefix(path, filepath.Dir(start))))
		switch op := random.IntN(23); op {
		case 0, 1, 2, 3:
			run("mkdir "+filepath.Dir(path), os.MkdirAll(filepath.Dir(path), 0o755))
			run("write "+path, os.WriteFile(path, []byte("{}"), 0o644))
			return []string{path}
		case 4, 5:
			run("delete "+path, os.Remove(path))
			return []string{path}
		case 6:
			dir := filepath.Join(start, pick(dirs[1:]))
			run("delete all "+dir, os.RemoveAll(dir))
			return []string{dir}
		case 7:
			from, to := filepath.Join(start, pick(dirs[1:])), filepath.Join(start, pick(dirs[1:]))
			run("rename "+from+" "+to, os.Rename(from, to))
			return []string{from, to}
		case 8:
			link := filepath.Join(start, "ln")
			_ = os.Remove(link)
			target := pick([]string{"d", "d/d", "..", "nested", "gone", "ln", outer})
			run("symlink ln "+target, os.Symlink(target, link))
			return []string{link}
		case 9:
			_ = os.Remove(path)
			target := pick([]string{"a.nix", "b.nix", "../a.nix", "d", "gone"})
			run("symlink "+path+" "+target, os.Symlink(target, path))
			return []string{path}
		case 10:
			mode := os.FileMode(0o755)
			if random.IntN(2) == 0 {
				mode = 0
			}
			dir := filepath.Join(start, "d")
			if info, err := os.Lstat(dir); err == nil && info.IsDir() {
				run(fmt.Sprintf("chmod %o %s", mode, dir), os.Chmod(dir, mode))
			}
			return []string{dir}
		case 11:
			gitRun("init", "-q")
		case 12, 13:
			gitRun("add", "--", rel)
		case 14:
			gitRun("add", "-A")
		case 15:
			gitRun("rm", "-rq", "--cached", "--", rel)
		case 16:
			gitRun("commit", "-qm", "x")
			gitRun("checkout", "-qf", pick([]string{"HEAD", "HEAD~1"}))
			return []string{path}
		case 17:
			nested := filepath.Join(start, "nested")
			if random.IntN(2) == 0 {
				run("init nested", os.MkdirAll(filepath.Join(nested, ".git"), 0o755))
			} else {
				run("remove nested/.git", os.RemoveAll(filepath.Join(nested, ".git")))
			}
			return []string{nested}
		case 18:
			lock := filepath.Join(start, "flake.lock")
			run("lock", os.WriteFile(lock, []byte(strconv.Itoa(random.IntN(100))), 0o644))
			return []string{lock}
		case 19:
			flake := filepath.Join(start, "flake.nix")
			if random.IntN(2) == 0 {
				run("delete flake", os.Remove(flake))
			} else {
				run("write flake", os.WriteFile(flake, []byte("{}"), 0o644))
			}
			return []string{flake}
		case 20, 21:
			file := filepath.Join(pick([]string{outer, start, filepath.Join(start, "d")}), ".gitignore")
			if random.IntN(4) == 0 {
				run("delete "+file, os.Remove(file))
				return []string{file}
			}
			text := pick([]string{"d/\n", "/d\n", "nested\n", "d/*\n!d/d/\n", "ws/\n", "b.nix\n", "\n"})
			run(fmt.Sprintf("write %s %q", file, text), os.WriteFile(file, []byte(text), 0o644))
			return []string{file}
		case 22:
			text := pick([]string{"d/d/\n", "nested\n", ""})
			run(fmt.Sprintf("write exclude %q", text), os.WriteFile(filepath.Join(repoDir, ".git", "info", "exclude"), []byte(text), 0o644))
		}
		return nil
	}
	t.Cleanup(func() { // a directory without permissions may have been renamed
		_ = filepath.WalkDir(outer, func(path string, entry os.DirEntry, _ error) error {
			if entry.IsDir() {
				_ = os.Chmod(path, 0o755)
			}
			return nil
		})
	})

	client := newModelClient(t, start, nil)
	open := map[string]bool{}
	for round := range 40 {
		quiet := round%4 == 3 // no events at all: Poll must be enough for open files
		lossy := round%4 == 0 // only a look at the whole workspace finds the rest, and what quiet missed
		var events []string
		for range 1 + random.IntN(6) {
			reported := operate()
			if !quiet && (!lossy || random.IntN(3) > 0) {
				events = append(events, reported...)
				if random.IntN(3) == 0 {
					events = append(events, reported...)
				}
			}
			switch random.IntN(6) {
			case 0: // deliver some events early, in any order
				random.Shuffle(len(events), func(i, j int) { events[i], events[j] = events[j], events[i] })
				half := len(events) / 2
				for _, path := range events[:half] {
					client.keeper.Touch(path)
				}
				events = events[half:]
			case 1:
				path := pick(openable)
				open[path] = !open[path]
				history = append(history, fmt.Sprintf("open %s: %v", path, open[path]))
				client.keeper.SetOpen(path, open[path])
				if open[path] {
					client.compute(path)
				} else if state := client.keeper.State(); state == nil || !state.hasFile(path) {
					client.mu.Lock()
					delete(client.view, path)
					client.mu.Unlock()
				}
			}
		}
		history = append(history, "-- check, quiet="+strconv.FormatBool(quiet))
		if !quiet {
			client.keeper.Touch(events...)
			if lossy {
				client.keeper.Touch()
			}
		}
		client.keeper.Poll()
		waitIdle(t, client.keeper)

		var opened []string
		for path, is := range open {
			if is {
				opened = append(opened, path)
			}
		}
		fresh := newModelClient(t, start, opened)
		waitIdle(t, fresh.keeper)
		got, want := client.snapshot(), fresh.snapshot()
		if quiet {
			for path := range want {
				if !open[path] {
					delete(want, path)
				}
			}
			for path := range got {
				if !open[path] {
					delete(got, path)
				}
			}
		} else if a, b := client.keeper.State(), fresh.keeper.State(); a.Root != b.Root || !slices.Equal(a.Files, b.Files) {
			fail("state = %s %v\nfresh = %s %v", a.Root, a.Files, b.Root, b.Files)
		}
		fresh.keeper.Close()
		for path := range maps.Keys(want) {
			if got[path] != want[path] {
				fail("%s\n got %s\nwant %s", path, got[path], want[path])
			}
		}
		for path := range got {
			if _, ok := want[path]; !ok {
				fail("%s still has a view", path)
			}
		}
	}
}
