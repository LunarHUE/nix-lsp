package server

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

// firstPass opens root with a server that keeps its results in dir, and returns what the
// client shows and which symbols it finds after the first pass.
func firstPass(t *testing.T, dir, root string, settings map[string]any) (map[string][]protocolDiagnostic, []SymbolInformation) {
	t.Helper()
	h := newTestHandler()
	defer h.Close()
	h.files.dir = dir
	if _, err := h.Handle(context.Background(), "initialize", mustJSON(t, map[string]any{
		"rootUri": mustURI(t, root), "initializationOptions": settings,
	})); err != nil {
		t.Fatal(err)
	}
	settle(t, h)
	if dir != "" {
		eventually(t, "the end of the pass", func() bool {
			h.files.mu.Lock()
			defer h.files.mu.Unlock()
			return h.files.path != "" && !h.files.open
		})
	}
	found := map[string][]protocolDiagnostic{}
	for uri, params := range h.notifier.(*recorder).shown {
		if len(params.Diagnostics) > 0 {
			found[uri] = params.Diagnostics
		}
	}
	return found, requestWorkspaceSymbols(t, h, "a")
}

// TestFileCacheChangesNothing starts a server again and again on a workspace that
// changes in between. With the results of the runs before, it must show the same as a
// server without them.
func TestFileCacheChangesNothing(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 11))
			root, dir := t.TempDir(), t.TempDir()
			path := func() string { return filepath.Join(root, fmt.Sprintf("d%d/f%d.nix", r.IntN(2), r.IntN(8))) }
			write := func(path string) {
				var b strings.Builder
				b.WriteString("{ pkgs, config, lib, ... }:\n{\n")
				for i := range 1 + r.IntN(3) {
					name := fmt.Sprintf("f%d.nix", r.IntN(8))
					fmt.Fprintf(&b, []string{
						"  a%d = import ./%s;\n",
						"  a%d = import ./%s;\n",
						"  a%d = builtins.readFile ./%s;\n",
						"  a%d = if builtins.pathExists ./%[2]s then import ./%[2]s else 1;\n",
						"  a%d = pkgs.htop; # %s\n",
						"  a%d = pkgs.htoop; # %s\n",
						"  networking.firewal.a%d = true; # %s\n",
						"  a%d = let unused = 1; in 2; # %s\n",
						"  # nixls: ignore\n  a%d = import ./%s;\n",
						"  a%d = ; # %s\n",
						"  a%d = 1; # %s\n",
					}[r.IntN(11)], i, name)
				}
				writeFile(t, path, b.String()+"}\n")
				old := time.Now().Add(-time.Duration(1+r.IntN(1000)) * time.Hour)
				if r.IntN(3) > 0 {
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			git := func(args ...string) {
				if out, err := gitOutput(t, root, args...); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = { self }: { a = import ./d0/f0.nix; }; }")
			git("init", "-q")
			for range 14 {
				write(path())
			}
			for round := range 8 {
				for range r.IntN(5) {
					switch r.IntN(4) {
					case 0, 1:
						write(path())
					case 2:
						_ = os.Remove(path())
					case 3:
						git("add", fmt.Sprintf("d%d", r.IntN(2)))
					}
				}
				settings := map[string]any{"optionsPath": "off", "packagesPath": "off"}
				if r.IntN(3) > 0 {
					settings["optionsPath"] = optionsFixturePath(t)
				}
				if r.IntN(3) > 0 {
					settings["packagesPath"] = packagesFixturePath(t)
				}
				got, gotSymbols := firstPass(t, dir, root, settings)
				want, wantSymbols := firstPass(t, "", root, settings)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("round %d: shows\n%+v\nwithout the cache\n%+v", round, got, want)
				}
				if !reflect.DeepEqual(gotSymbols, wantSymbols) {
					t.Fatalf("round %d: finds the symbols\n%+v\nwithout the cache\n%+v", round, gotSymbols, wantSymbols)
				}
			}
		})
	}
}

// reopen ends c and returns the cache of the next run.
func reopen(c *fileCache, root string) *fileCache {
	c.finish()
	next := &fileCache{dir: c.dir}
	next.start(root)
	return next
}

// TestFileCacheKey checks that an entry answers for the same inputs only, and that
// desired uses it then.
func TestFileCacheKey(t *testing.T) {
	opts, pkgs := loadDatasets(t)
	root := t.TempDir()
	path := filepath.Join(root, "a.nix")
	const source = "{ config, pkgs, ... }: { a = pkgs.qqxxyyzzvv; }"
	old := time.Unix(1e9, 0)
	write := func(source string) {
		writeFile(t, path, source)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	write(source)
	keeper := project.NewKeeper(func(project.Change) {})
	defer keeper.Close()
	keeper.Start(root)
	if err := keeper.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := &fileCache{dir: t.TempDir()}
	c.start(root)
	base := Snapshot{Disk: keeper.State(), Options: opts, Packages: pkgs}
	names := func(snap Snapshot) symbols.Signature {
		result, err := desired(context.Background(), keeper, c, &snap, path)
		if err != nil || len(result.Diagnostics) > 0 || !result.UsesPackages {
			t.Fatalf("desired() = %+v, %v", result, err)
		}
		return result.names
	}
	real := names(base)
	if real.Append(nil) == nil {
		t.Fatal("no signature")
	}
	c = reopen(c, root)

	// An entry with a false signature shows whether the answer is from the cache.
	marked := symbols.Sign(must(facts.NewFile([]byte("{ marked = 1; }")).Scopes(context.Background())), nil)
	key := c.key(&base, base.flakeOf(path), []byte(source))
	if c.stored[key] == nil {
		t.Fatal("the first run left no entry")
	}
	mark := func() {
		c.put(key, savedFile{names: marked, usesPackages: true}, base.flakeOf(path))
		c = reopen(c, root)
	}
	mark()
	if got := names(base); !reflect.DeepEqual(got, marked) {
		t.Error("the same inputs did not use the cache")
	}
	for name, change := range map[string]func(*Snapshot){
		"dialect":       func(s *Snapshot) { s.Dialect = dialect.Dialect{}.WithFeatures([]string{"flakes"}, nil) },
		"releases":      func(s *Snapshot) { s.Releases = renamed.Releases{NixOS: 1} },
		"no options":    func(s *Snapshot) { s.Options = nil },
		"no packages":   func(s *Snapshot) { s.Packages = nil },
		"guessed data":  func(s *Snapshot) { d := *pkgs; d.ID = dataset.ID{Channel: d.ID.Channel}; s.Packages = &d },
		"other channel": func(s *Snapshot) { d := *opts; d.ID.Channel = "other"; s.Options = &d },
	} {
		mark()
		snap := base
		change(&snap)
		if got := names(snap); !reflect.DeepEqual(got, real) {
			t.Errorf("%s: used the entry of another state", name)
		}
	}
	mark()
	write(source + " ")
	if got := names(base); reflect.DeepEqual(got, marked) {
		t.Error("another content used the entry")
	}
	write(source)
	c.finish()
	if got := names(base); !reflect.DeepEqual(got, real) {
		t.Error("the cache is in use after the first pass")
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

// TestDamagedFileCache checks that a file that is cut, changed or from another program
// counts as none.
func TestDamagedFileCache(t *testing.T) {
	c := &fileCache{dir: t.TempDir()}
	c.start("/w")
	saved := savedFile{refs: []string{"./a", "../b"}, files: []string{"./c"}, names: symbols.Sign(must(facts.NewFile([]byte("{ abc = 1; }")).Scopes(context.Background())), []byte("{ abc = 1; }"))}
	for _, key := range []string{"0123456789abcdef", "fedcba9876543210"} {
		c.put(key, saved, &flakeData{})
	}
	magic, path := c.magic, c.path
	c.finish()
	data := must(os.ReadFile(path))
	keys, entries := readEntries(data, magic)
	if len(keys) != 2 {
		t.Fatalf("%d entries, want 2", len(keys))
	}
	entry := entries[keys[0]]
	if got, ok := decodeFile(entry); !ok || !reflect.DeepEqual(got, saved) {
		t.Errorf("read %+v, %v, want %+v", got, ok, saved)
	}
	for n := range entry {
		decodeFile(entry[:n]) // must not panic
	}
	if _, ok := decodeFile(nil); ok {
		t.Error("a missing entry has an answer")
	}
	broken := func(what string, data, magic []byte) {
		if keys, _ := readEntries(data, magic); keys != nil {
			t.Errorf("%s: still read", what)
		}
	}
	for i := range data {
		broken(fmt.Sprintf("cut at %d", i), data[:i], magic)
		data[i] ^= 1
		broken(fmt.Sprintf("byte %d changed", i), data, magic)
		data[i] ^= 1
	}
	broken("another program", data, append([]byte("x"), magic[1:]...))
}

// TestFileCacheKeepsSomeUnused checks that the results of another branch survive a run,
// but that the file does not grow for ever.
func TestFileCacheKeepsSomeUnused(t *testing.T) {
	c := &fileCache{dir: t.TempDir()}
	put := func(from, to int) {
		for i := from; i < to; i++ {
			c.put(fmt.Sprintf("%016d", i), savedFile{}, &flakeData{})
		}
	}
	c.start("/w")
	put(0, 10)
	c = reopen(c, "/w")
	put(10, 20)
	c = reopen(c, "/w")
	if len(c.known) != 20 {
		t.Errorf("%d entries, want those of both branches", len(c.known))
	}
	put(20, 30)
	c = reopen(c, "/w")
	keys := maps.Clone(c.stored)
	for i := 10; i < 30; i++ {
		delete(keys, fmt.Sprintf("%016d", i))
	}
	if len(c.known) != 20 || len(keys) != 0 {
		t.Errorf("%d entries, %d of them of the oldest run", len(c.known), len(keys))
	}

	// What nobody has used for long goes away.
	gone := filepath.Join(c.dir, "gone.cache")
	writeFile(t, gone, "")
	old := time.Now().Add(-2 * cacheMaxAge)
	if err := os.Chtimes(gone, old, old); err != nil {
		t.Fatal(err)
	}
	c.finish()
	if _, err := os.Stat(gone); err == nil {
		t.Error("an old file is still there")
	}
}
