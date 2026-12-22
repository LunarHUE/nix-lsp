package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

// These tests download from a fake source in a synctest bubble, so
// synctest.Wait returns once discovery, loading and publishing are done, and a
// bubble fails if a goroutine outlives Close.

// fakeChannels serves the two fixtures for every channel, padded past the size
// checks, and records each request. A body under "channel kind" is for that channel
// only.
type fakeChannels struct {
	bodies map[string][]byte

	mu       sync.Mutex
	requests []string
}

func newFakeChannels(t *testing.T) *fakeChannels {
	t.Helper()
	pad := func(entries map[string]any, name string, n int, entry any) {
		for i := range n {
			entries[fmt.Sprintf(name, i)] = entry
		}
	}
	read := func(path string) map[string]any {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	optionsDoc := read(optionsFixturePath(t))
	pad(optionsDoc, "filler.o%d", optionsSpec.Min, map[string]any{"type": "boolean"})
	packagesDoc := read(packagesFixturePath(t))
	pad(packagesDoc["packages"].(map[string]any), "fillerPackages.p%d", packagesSpec.Min, map[string]any{})
	return &fakeChannels{bodies: map[string][]byte{
		"options": mustJSON(t, optionsDoc), "packages": mustJSON(t, packagesDoc),
	}}
}

func (f *fakeChannels) fetch(_ context.Context, channel, kind string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, channel+" "+kind)
	body, ok := f.bodies[channel+" "+kind]
	if !ok {
		body = f.bodies[kind]
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (f *fakeChannels) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// lockFor renders a flake.lock whose nixpkgs follows ref.
func lockFor(ref string) string {
	return fmt.Sprintf(`{"version":7,"root":"root","nodes":{"root":{"inputs":{"nixpkgs":"nixpkgs"}},`+
		`"nixpkgs":{"original":{"type":"github","owner":"NixOS","repo":"nixpkgs","ref":%q}}}}`, ref)
}

// startDownloading starts a handler that downloads from fake, for a project with
// the given flake.lock ("" for none), and waits for it to settle.
func startDownloading(t *testing.T, fake *fakeChannels, lock string) (*Handler, string) {
	t.Helper()
	root := t.TempDir()
	if lock != "" {
		writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
		writeFile(t, filepath.Join(root, "flake.lock"), lock)
	}
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	handler.openDatasets(fake.fetch, t.TempDir())
	initWorkspace(t, handler, root)
	synctest.Wait()
	return handler, root
}

// wantChannels asks for both datasets, waits for them and checks their origin.
func wantChannels(t *testing.T, handler *Handler, options, packages dataset.ID) {
	t.Helper()
	handler.options.Snapshot()
	handler.packages.Snapshot()
	synctest.Wait()
	optionsData, packagesData := handler.options.Snapshot(), handler.packages.Snapshot()
	if optionsData == nil || packagesData == nil {
		t.Fatalf("snapshots = %v, %v; want both loaded", optionsData, packagesData)
	}
	if optionsData.ID != options || packagesData.ID != packages {
		t.Fatalf("channels = %+v, %+v; want %+v, %+v", optionsData.ID, packagesData.ID, options, packages)
	}
}

// hoverValue opens src and returns the hover text on needle.
func hoverValue(t *testing.T, handler *Handler, uri, src, needle string) string {
	t.Helper()
	line, char := posOf(t, src, needle, 0)
	hover := requestHover(t, handler, uri, line, char+1)
	if hover == nil {
		t.Fatalf("hover on %s = null", needle)
	}
	return hover.Contents.Value
}

const datasetModule = `{ config, pkgs, ... }:
{
  networking.firewall.enable = true;
  networking.firewal.enable = true;
  environment.systemPackages = [ pkgs.htop pkgs.htoop pkgs.runtimeShell ];
}
`

func TestLockChangeReloadsDatasets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, root := startDownloading(t, newFakeChannels(t), lockFor("nixos-25.05"))
		stable := dataset.ID{Channel: "nixos-25.05", Exact: true}
		wantChannels(t, handler, stable, stable)

		uri := mustURI(t, filepath.Join(root, "mod.nix"))
		openDocument(t, handler, uri, datasetModule)
		check := func(channel string) {
			t.Helper()
			synctest.Wait()
			if got, want := hoverValue(t, handler, uri, datasetModule, "enable"),
				"https://github.com/NixOS/nixpkgs/blob/"+channel+"/nixos/modules/services/networking/firewall.nix"; !strings.Contains(got, want) {
				t.Errorf("option hover lacks %s:\n%s", want, got)
			}
			if got, want := hoverValue(t, handler, uri, datasetModule, "htop"),
				"*"+channel+" channel data — an overlay may change the actual version*"; !strings.Contains(got, want) {
				t.Errorf("package hover lacks %s:\n%s", want, got)
			}
			// The curated names are not channel data.
			if got := hoverValue(t, handler, uri, datasetModule, "runtimeShell"); strings.Contains(got, "channel data") {
				t.Errorf("well-known hover names a channel:\n%s", got)
			}
		}
		check("nixos-25.05")

		lockPath := filepath.Join(root, "flake.lock")
		writeFile(t, lockPath, lockFor("nixos-25.11"))
		sendWatchedFiles(t, handler, []map[string]any{{"uri": mustURI(t, lockPath), "type": 2}})
		check("nixos-25.11")
		next := dataset.ID{Channel: "nixos-25.11", Exact: true}
		wantChannels(t, handler, next, next)
	})
}

// TestProjectWithoutLock covers a plain directory of modules: hovers work, but
// nothing says which nixpkgs it uses, so no name is called unknown.
func TestProjectWithoutLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, root := startDownloading(t, newFakeChannels(t), "")
		guess := dataset.ID{Channel: "nixos-unstable"}
		wantChannels(t, handler, guess, guess)

		uri := mustURI(t, filepath.Join(root, "mod.nix"))
		openDocument(t, handler, uri, datasetModule)
		synctest.Wait()
		hoverValue(t, handler, uri, datasetModule, "htop")
		for _, code := range []string{datadiag.CodeUnknownOption, datadiag.CodeUnknownPackage} {
			if d, ok := diagnosticWithCode(settled(t, handler, uri), code); ok {
				t.Errorf("unexpected %s: %s", code, d.Message)
			}
		}
	})
}

func TestUnknownNamesInLockedProject(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler, root := startDownloading(t, newFakeChannels(t), lockFor("nixos-unstable"))
		uri := mustURI(t, filepath.Join(root, "mod.nix"))
		openDocument(t, handler, uri, datasetModule)
		synctest.Wait()
		for _, code := range []string{datadiag.CodeUnknownOption, datadiag.CodeUnknownPackage} {
			if _, ok := diagnosticWithCode(settled(t, handler, uri), code); !ok {
				t.Errorf("no %s in %+v", code, settled(t, handler, uri))
			}
		}
	})
}

// TestDatasetsLoadOnFirstUse counts downloads over a session. Initialize checks
// flake.nix, which needs options. Packages wait for a request about one.
func TestDatasetsLoadOnFirstUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeChannels(t)
		handler, root := startDownloading(t, fake, lockFor("nixos-unstable"))
		step := func(when, want string) {
			t.Helper()
			synctest.Wait()
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if got := strings.Join(fake.requests, ", "); got != want {
				t.Fatalf("downloads %s: %q, want %q", when, got, want)
			}
		}
		step("after initialize", "nixos-unstable options")

		const src = "{ config, pkgs, ... }: { environment.systemPackages = [ pkgs.htop ]; }\n"
		uri := mustURI(t, filepath.Join(root, "mod.nix"))
		openDocument(t, handler, uri, src)
		step("after opening a module", "nixos-unstable options")

		line, char := posOf(t, src, "htop", 0)
		requestHover(t, handler, uri, line, char+1)
		step("after a package hover", "nixos-unstable options, nixos-unstable packages")
		if got := hoverValue(t, handler, uri, src, "htop"); !strings.Contains(got, "3.5.1") {
			t.Errorf("hover = %s, want the version", got)
		}
	})
}

// TestInitializeWithoutRoot covers a client that opens a single file.
func TestInitializeWithoutRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newTestHandler()
		defer handler.Close()
		handler.openDatasets(newFakeChannels(t).fetch, t.TempDir())
		if _, err := handler.Handle(t.Context(), "initialize", mustJSON(t, map[string]any{})); err != nil {
			t.Fatalf("initialize error = %v", err)
		}
		synctest.Wait()
		guess := dataset.ID{Channel: "nixos-unstable"}
		wantChannels(t, handler, guess, guess)
	})
}

// TestNamedDatasetsNeverDownload covers "off" and an explicit path.
func TestNamedDatasetsNeverDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeChannels(t)
		handler := newTestHandler()
		defer handler.Close()
		handler.openDatasets(fake.fetch, t.TempDir())
		initWithDatasets(t, handler, t.TempDir(), optionsFixturePath(t), "off")
		synctest.Wait()
		if n := fake.count(); n != 0 {
			t.Errorf("%d downloads, want none", n)
		}
		if data := handler.options.Snapshot(); data == nil || data.ID != (dataset.ID{Exact: true}) {
			t.Errorf("options snapshot = %+v, want the named file", data)
		}
		if data := handler.packages.Snapshot(); data != nil {
			t.Errorf("packages snapshot = %+v, want none", data)
		}
	})
}

func TestCloseAbortsDatasetDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newTestHandler()
		handler.openDatasets(func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, t.TempDir())
		handler.options.Snapshot()
		handler.packages.Snapshot()
		initWorkspace(t, handler, t.TempDir())
		synctest.Wait()
		handler.Close()
	})
}

// A store has its data a moment before it tells the session. A file that is checked in
// between must still end up with the warnings that need the data.
func TestDataBeforeItIsAnnounced(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "flake.lock"), lockAt(t, "2026-06-15"))
	path := filepath.Join(root, "one.nix")
	writeFile(t, path, "{ config, ... }:\n{\n  hardware.opengl.enable = true;\n}\n")

	handler := newTestHandler()
	defer handler.Close()
	announce, loaded := make(chan struct{}), make(chan struct{})
	var once sync.Once
	handler.options = dataset.New(optionsSpec, nil, "", func() {
		once.Do(func() { close(loaded); <-announce })
		handler.datasetsChanged()
	})
	defer close(announce)
	handler.options.WantFile(optionsFixturePath(t))
	go handler.options.Snapshot()
	<-loaded

	initWithDatasets(t, handler, root, optionsFixturePath(t), packagesFixturePath(t))
	waitForDiagnostics(t, handler, mustURI(t, path), 1)
}
