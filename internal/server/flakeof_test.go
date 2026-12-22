package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// oldModule has names that only the old release has, and the same ones without the
// typing mistake, which the old release does not have.
const oldModule = `{ config, pkgs, ... }:
{
  networking.firewal.enable = true;
  networking.firewall.enable = true;
  environment.systemPackages = [ pkgs.htoop pkgs.htop ];
}
`

// addOldRelease gives nixos-25.05 other data than the other channels.
func addOldRelease(fake *fakeChannels) {
	swap := strings.NewReplacer("networking.firewall", "networking.firewal", `"firewall"`, `"firewal"`,
		`"htop"`, `"htoop"`, "htop-3.5.1", "htoop-1.0", "3.5.1", "1.0")
	for _, kind := range []string{"options", "packages"} {
		fake.bodies["nixos-25.05 "+kind] = []byte(swap.Replace(string(fake.bodies[kind])))
	}
}

// manyFlakes starts a server for a root flake on unstable with a flake on an old
// release in old, one on the root's release in same, and one without a lock in
// old/bare. mod.nix in each is closed. The requests of the start are cleared.
func manyFlakes(t *testing.T) (*Handler, *fakeChannels, string) {
	t.Helper()
	fake := newFakeChannels(t)
	addOldRelease(fake)
	root := t.TempDir()
	for dir, lock := range map[string]string{
		".": lockFor("nixos-unstable"), "old": lockFor("nixos-25.05"), "same": lockFor("nixos-unstable"), "old/bare": "",
	} {
		at := filepath.Join(root, filepath.FromSlash(dir))
		writeFile(t, filepath.Join(at, "flake.nix"), "{ outputs = _: { }; }")
		writeFile(t, filepath.Join(at, "mod.nix"), oldModule)
		if lock != "" {
			writeFile(t, filepath.Join(at, "flake.lock"), lock)
		}
	}
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	handler.openDatasets(fake.fetch, t.TempDir())
	initWorkspace(t, handler, root)
	synctest.Wait()
	return handler, fake, root
}

func (f *fakeChannels) asked(request string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == request {
			n++
		}
	}
	return n
}

// unknownNames lists what the warnings about unknown names in uri point at.
func unknownNames(t *testing.T, handler *Handler, uri, source string) string {
	t.Helper()
	synctest.Wait()
	lines := strings.Split(source, "\n")
	var names []string
	for _, d := range settled(t, handler, uri) {
		if d.Code == datadiag.CodeUnknownOption || d.Code == datadiag.CodeUnknownPackage {
			r := d.Range
			names = append(names, lines[r.Start.Line][r.Start.Character:r.End.Character])
		}
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func closeDocument(t *testing.T, handler *Handler, uri string) {
	t.Helper()
	params := mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}})
	if _, err := handler.Handle(context.Background(), "textDocument/didClose", params); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

func TestNearestFlakeDecides(t *testing.T) {
	const newNames, oldNames = "firewal htoop", "firewall"
	for _, tc := range []struct{ dir, unknown, channel string }{
		{".", newNames, "nixos-unstable"},
		{"same", newNames, "nixos-unstable"},
		{"old", oldNames, "nixos-25.05"},
		{"old/bare", oldNames, "nixos-25.05"},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				handler, fake, root := manyFlakes(t)
				uri := mustURI(t, filepath.Join(root, filepath.FromSlash(tc.dir), "mod.nix"))
				openDocument(t, handler, uri, oldModule)
				synctest.Wait()
				if got := unknownNames(t, handler, uri, oldModule); got != tc.unknown {
					t.Errorf("unknown names = %q, want %q", got, tc.unknown)
				}

				option, pkg := "firewall", "htop"
				if tc.channel == "nixos-25.05" {
					option, pkg = "firewal", "htoop"
				}
				enabled := "{ networking." + option + ".enable = true; }"
				openDocument(t, handler, uri, enabled)
				if got := hoverValue(t, handler, uri, enabled, "enable"); !strings.Contains(got, "/blob/"+tc.channel+"/") {
					t.Errorf("option hover = %s", got)
				}
				openDocument(t, handler, uri, oldModule)
				if got := hoverValue(t, handler, uri, oldModule, pkg); !strings.Contains(got, tc.channel+" channel data") {
					t.Errorf("package hover = %s", got)
				}

				for _, c := range []struct{ source, want string }{
					{"{ pkgs, ... }: { networking.| }", option},
					{"{ pkgs, ... }: { a = pkgs." + pkg[:2] + "|; }", pkg},
					{"{ pkgs, ... }: { a = with pkgs; [ " + pkg[:2] + "| ]; }", pkg},
				} {
					uri, line, character := openAt(t, handler, root, tc.dir+"/typed.nix", c.source)
					list := requestCompletionList(t, handler, uri, line, character)
					at := -1
					if list != nil {
						at = slices.IndexFunc(list.Items, func(i CompletionItem) bool { return i.Label == c.want })
					}
					if at < 0 {
						t.Errorf("completion in %s = %+v, want %s", c.source, list, c.want)
						continue
					}
					item := list.Items[at]
					if item.Data == nil {
						continue // a group
					}
					resolved, err := handler.Handle(t.Context(), "completionItem/resolve", mustJSON(t, item))
					if err != nil {
						t.Fatal(err)
					}
					if doc := resolved.(CompletionItem).Documentation; doc == nil || !strings.Contains(doc.Value, tc.channel) {
						t.Errorf("resolved %s = %+v, want data of %s", c.want, doc, tc.channel)
					}
				}
				// One copy for all flakes on a channel.
				for _, request := range fake.requests {
					if n := fake.asked(request); n != 1 {
						t.Errorf("%d downloads of %s", n, request)
					}
				}
			})
		})
	}
}

// Closed files of a nested flake neither load its data nor get answers from the
// root's.
func TestClosedNestedFilesLoadNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, fake, root := manyFlakes(t)
		uri := mustURI(t, filepath.Join(root, "old", "mod.nix"))
		if got := unknownNames(t, handler, uri, oldModule); got != "" {
			t.Errorf("unknown names = %q before the data is there", got)
		}
		if n := fake.asked("nixos-25.05 options") + fake.asked("nixos-25.05 packages"); n != 0 {
			t.Errorf("%d downloads for closed files", n)
		}
		same := mustURI(t, filepath.Join(root, "same", "mod.nix"))
		if got := unknownNames(t, handler, same, oldModule); got != "firewal htoop" {
			t.Errorf("unknown names in the flake on the root's release = %q", got)
		}
	})
}

func TestNestedDataGoesWithItsLastFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, _, root := manyFlakes(t)
		loaded := func() bool {
			return handler.nestedOptions.Loaded("nixos-25.05") != nil || handler.nestedPackages.Loaded("nixos-25.05") != nil
		}
		uri := mustURI(t, filepath.Join(root, "old", "mod.nix"))
		closed := mustURI(t, filepath.Join(root, "old", "bare", "mod.nix"))
		openDocument(t, handler, uri, oldModule)
		synctest.Wait()

		time.Sleep(10 * nestedLinger)
		synctest.Wait()
		if !loaded() {
			t.Fatal("the data went away while a file was open")
		}
		if got := unknownNames(t, handler, closed, oldModule); got != "firewall" {
			t.Errorf("unknown names in a closed file = %q while the data is there", got)
		}

		closeDocument(t, handler, uri)
		time.Sleep(nestedLinger / 2)
		synctest.Wait()
		if !loaded() {
			t.Error("the data went away at once")
		}
		time.Sleep(3 * nestedLinger)
		synctest.Wait()
		if loaded() {
			t.Error("the data stayed after its last file closed")
		}
		for _, f := range handler.session.Snapshot().Flakes {
			if f.Dir == "old" && (f.Options != nil || f.Packages != nil) {
				t.Error("the snapshot still holds the data")
			}
		}
		if got := unknownNames(t, handler, closed, oldModule); got != "" {
			t.Errorf("unknown names = %q after the data went away", got)
		}

		openDocument(t, handler, uri, oldModule)
		if got := unknownNames(t, handler, uri, oldModule); got != "firewall" {
			t.Errorf("unknown names = %q after opening the file again", got)
		}
	})
}

func TestNestedLockChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, _, root := manyFlakes(t)
		uri := mustURI(t, filepath.Join(root, "old", "mod.nix"))
		lock := filepath.Join(root, "old", "flake.lock")
		openDocument(t, handler, uri, oldModule)
		check := func(when, want string) {
			t.Helper()
			sendWatchedFiles(t, handler, []map[string]any{{"uri": mustURI(t, lock), "type": 2}})
			if got := unknownNames(t, handler, uri, oldModule); got != want {
				t.Errorf("%s: unknown names = %q, want %q", when, got, want)
			}
		}
		check("at first", "firewall")
		writeFile(t, lock, lockFor("nixos-unstable"))
		check("on the root's release", "firewal htoop")
		if handler.nestedOptions.Loaded("nixos-unstable") != nil {
			t.Error("a second copy of the root's data")
		}
		writeFile(t, lock, lockFor("nixos-25.05"))
		check("back on the old one", "firewall")
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		check("without a lock", "firewal htoop")
		writeFile(t, lock, lockFor("nixos-25.05"))
		check("with a new lock", "firewall")

		// The root catches up, and the data is shared from then on.
		lock = filepath.Join(root, "flake.lock")
		writeFile(t, lock, lockFor("nixos-25.05"))
		check("the root on the old one too", "firewall")
		if handler.nestedOptions.Loaded("nixos-25.05") != nil || handler.nestedPackages.Loaded("nixos-25.05") != nil {
			t.Error("the pool kept data that the root has")
		}
	})
}

func TestNestedJump(t *testing.T) {
	root := t.TempDir()
	const source = "{ pkgs, ... }: { a = pkgs.hel|lo; }"
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "flake.lock"), lockFor("nixos-unstable"))
	writeFile(t, filepath.Join(root, "sub", "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "sub", "flake.lock"), pinnedLock)
	handler := newTestHandler()
	defer handler.Close()
	nixpkgs := pinTestNixpkgs(t, handler)
	initWorkspace(t, handler, root)
	if got := jump(t, handler, root, nixpkgs, "sub/mod.nix", source); got != "pkgs/by-name/he/hello/package.nix:1" {
		t.Errorf("jump in the nested flake = %q", got)
	}
	if got := jump(t, handler, root, nixpkgs, "mod.nix", source); got != "" {
		t.Errorf("jump in the root flake = %q, which pins another nixpkgs", got)
	}
}

// The checks and lenses of flake.nix run for a nested one that has its own lock.
func TestNestedFlakeFile(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	for dir, lock := range map[string]string{"locked": flakeLockFixture, "bare": ""} {
		writeFile(t, filepath.Join(root, dir, "flake.nix"), flakeFixture)
		if lock != "" {
			writeFile(t, filepath.Join(root, dir, "flake.lock"), lock)
		}
	}
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	for dir, own := range map[string]bool{"locked": true, "bare": false} {
		uri := mustURI(t, filepath.Join(root, dir, "flake.nix"))
		openDocument(t, handler, uri, flakeFixture)
		_, stale := diagnosticWithCode(settled(t, handler, uri), flake.CodeInputNotLocked)
		if stale != own {
			t.Errorf("%s: input missing from the lock reported = %t, want %t: %+v", dir, stale, own, settled(t, handler, uri))
		}
		lenses, err := handler.Handle(t.Context(), lsp.MethodTextDocumentCodeLens, mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}))
		if err != nil {
			t.Fatal(err)
		}
		if some := strings.Contains(string(mustJSON(t, lenses)), "command"); some != own {
			t.Errorf("%s: lenses = %s", dir, mustJSON(t, lenses))
		}
	}
}

// TestDataBeforeTheListing holds the walk over the workspace and asks for a hover.
func TestDataBeforeTheListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeChannels(t)
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
		writeFile(t, filepath.Join(root, "flake.lock"), lockFor("nixos-25.11"))
		const source = "{ networking.firewall.enable = true; }"
		handler := newTestHandler()
		defer handler.Close()
		handler.openDatasets(fake.fetch, t.TempDir())
		handler.configureDatasets(nil)
		handler.loadEarly(root)
		synctest.Wait()
		if handler.session.Snapshot().Disk != nil {
			t.Fatal("the workspace is listed")
		}
		uri := mustURI(t, filepath.Join(root, "mod.nix"))
		openDocument(t, handler, uri, source)
		if got := hoverValue(t, handler, uri, source, "enable"); !strings.Contains(got, "/nixos-25.11/") {
			t.Errorf("hover = %s", got)
		}
		if n := fake.asked("nixos-25.11 options"); n != 1 || fake.count() != 1 {
			t.Errorf("requests = %v", fake.requests)
		}
	})
}
