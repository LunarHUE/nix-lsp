package project

import (
	"path/filepath"
	"slices"
	"testing"
)

func nestedDirs(s *State) (dirs []string) {
	for _, f := range s.Nested {
		dirs = append(dirs, f.Dir)
	}
	return dirs
}

func TestFlakeOf(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "flake.lock", "root", "a.nix", "{}",
		"t/flake.nix", "{}", "t/flake.lock", "t", "t/m.nix", "{}",
		"t/deep/flake.nix", "{}", "t/deep/flake.lock", "deep", "t/deep/x/m.nix", "{}",
		"t/bare/flake.nix", "{}", "t/bare/m.nix", "{}",
		"t-other/m.nix", "{}", "lockonly/flake.lock", "no", "lockonly/m.nix", "{}")
	state := startKeeper(t, root, nil).State()
	for _, test := range []struct {
		file, dir, lock string
		owns            bool
	}{
		{"flake.nix", ".", "root", true},
		{"a.nix", ".", "root", false},
		{"t/flake.nix", "t", "t", true},
		{"t/m.nix", "t", "t", false},
		{"t/new/unknown.nix", "t", "t", false},
		{"t/deep/x/m.nix", "t/deep", "deep", false},
		{"t/bare/flake.nix", "t", "t", false},
		{"t/bare/m.nix", "t", "t", false},
		{"t-other/m.nix", ".", "root", false},
		{"lockonly/m.nix", ".", "root", false},
	} {
		path := filepath.Join(root, filepath.FromSlash(test.file))
		f := state.FlakeOf(path)
		if f.Dir != test.dir || string(f.Lock) != test.lock || state.OwnsLock(path) != test.owns {
			t.Errorf("%s: flake %s with lock %s, owns it: %v; want %s, %s, %v",
				test.file, f.Dir, f.Lock, state.OwnsLock(path), test.dir, test.lock, test.owns)
		}
	}
	if got := len(state.FilesIn("t")); got != 6 {
		t.Errorf("FilesIn(t) has %d files, want 6", got)
	}
}

// TestNestedLockComesAndGoes covers both ways to learn of it: a report of the
// editor, and the look every two seconds.
func TestNestedLockComesAndGoes(t *testing.T) {
	for _, reported := range []bool{true, false} {
		root := tree(t, t.TempDir(), "flake.nix", "{}", "t/flake.nix", "{}", "t/m.nix", "{}")
		var log changeLog
		keeper := startKeeper(t, root, log.add)
		log.take()
		lock := filepath.Join(root, "t", "flake.lock")
		step := func(name, content, affected string, want ...string) {
			t.Helper()
			if reported {
				keeper.Touch(lock)
			} else {
				keeper.Poll()
			}
			waitIdle(t, keeper)
			log.expect(t, name, affected, "")
			state := keeper.State()
			if got := nestedDirs(state); !slices.Equal(got, want) {
				t.Errorf("%s: nested flakes = %q, want %q", name, got, want)
			}
			if got := string(state.FlakeOf(filepath.Join(root, "t", "m.nix")).Lock); got != content {
				t.Errorf("%s: lock = %q, want %q", name, got, content)
			}
		}
		step("none", "", "")
		writeFile(t, lock, "one")
		step("written", "one", "flake.nix", "t")
		step("the same", "one", "", "t")
		writeFile(t, lock, "three")
		step("changed", "three", "flake.nix", "t")
		remove(t, lock)
		step("deleted", "", "flake.nix")
	}
}

func TestNestedFlakeComesAndGoes(t *testing.T) {
	root := tree(t, t.TempDir(), "flake.nix", "{}", "t/m.nix", "{}", "t/flake.lock", "t")
	keeper := startKeeper(t, root, nil)
	step := func(want ...string) {
		t.Helper()
		flake := filepath.Join(root, "t", "flake.nix")
		// Without a path the Keeper reads the whole workspace, which must agree.
		for _, touch := range [][]string{{flake}, nil} {
			keeper.Touch(touch...)
			waitIdle(t, keeper)
			if got := nestedDirs(keeper.State()); !slices.Equal(got, want) {
				t.Errorf("nested flakes = %q, want %q", got, want)
			}
		}
	}
	step()
	tree(t, root, "t/flake.nix", "{}")
	step("t")
	remove(t, filepath.Join(root, "t", "flake.nix"))
	step()
}
