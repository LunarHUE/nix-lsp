package server

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// openWithFetch opens src in a project whose data comes from fetch.
func openWithFetch(t *testing.T, src string, fetch func(ctx context.Context, channel, kind string) (io.ReadCloser, error)) (*Handler, string) {
	t.Helper()
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	handler.openDatasets(fetch, t.TempDir())
	root := t.TempDir()
	writeFile(t, root+"/flake.nix", "{ outputs = _: { }; }")
	writeFile(t, root+"/flake.lock", lockFor("nixos-25.11"))
	writeFile(t, root+"/mod.nix", src)
	initWorkspace(t, handler, root)
	uri := mustURI(t, root+"/mod.nix")
	openDocument(t, handler, uri, src)
	return handler, uri
}

// The first hover in a project comes while the packages are still on their way.
func TestPackageHoverWaitsForDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeChannels(t)
		handler, uri := openWithFetch(t, pkgFixture, func(ctx context.Context, channel, kind string) (io.ReadCloser, error) {
			time.Sleep(7 * time.Second)
			return fake.fetch(ctx, channel, kind)
		})
		if got := hoverValue(t, handler, uri, pkgFixture, "claude-code"); !strings.Contains(got, "2.1.193") {
			t.Errorf("hover = %s, want the version", got)
		}
	})
}

// A download that takes too long, or fails, must say so. An empty hover looks broken.
func TestPackageHoverSaysWhatIsMissing(t *testing.T) {
	for _, test := range []struct {
		name, want string
		fetch      func(context.Context, string, string) (io.ReadCloser, error)
	}{
		{"slow", "still downloading", func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}},
		{"offline", "could not download", func(context.Context, string, string) (io.ReadCloser, error) {
			return nil, errors.New("offline")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				handler, uri := openWithFetch(t, pkgFixture, test.fetch)
				began := time.Now()
				got := hoverValue(t, handler, uri, pkgFixture, "claude-code")
				if !strings.Contains(got, test.want) || !strings.Contains(got, "nixos-25.11") {
					t.Errorf("hover = %s, want %q and the channel", got, test.want)
				}
				if took := time.Since(began); took > packageHoverWait {
					t.Errorf("hover took %v", took)
				}
				handler.Close()
			})
		})
	}
}

// What nixls describes by itself needs no download.
func TestBuilderHoverDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const src = `{ pkgs, ... }: { x = pkgs.runCommand "a" { } "touch $out"; }`
		handler, uri := openWithFetch(t, src, func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		began := time.Now()
		if got := hoverValue(t, handler, uri, src, "runCommand"); !strings.Contains(got, "runCommand name env script") {
			t.Errorf("hover = %s, want the arguments", got)
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("hover took %v", took)
		}
		handler.Close()
	})
}

func TestPackageHoverBelowAndBeside(t *testing.T) {
	for _, test := range []struct{ name, src, at, want, not string }{
		{"output", `{ pkgs, ... }: { x = pkgs.htop.dev; }`, "dev", "`dev` of **htop** `3.5.1`", ""},
		{"deep", `{ pkgs, ... }: { x = pkgs.htop.override.__functionArgs; }`, "__functionArgs", "`override.__functionArgs` of **htop**", ""},
		{"platform", `{ pkgs, ... }: { x = pkgs.stdenv.hostPlatform.system; }`, "system", "x86_64-linux", ""},
		// The data is of the project's nixpkgs, which may not be this one.
		{"other set", `{ pkgsGo, ... }: { x = pkgsGo.htop; }`, "htop", "`pkgsGo` can be another nixpkgs", "3.5.1"},
		{"numbered set", `{ clusterPkgs2505, ... }: { x = clusterPkgs2505.htop; }`, "htop", "Interactive process viewer", "3.5.1"},
		{"set of a configuration", `{ rc, ... }: { x = rc.pkgs.htop; }`, "htop", "`rc.pkgs` can be another nixpkgs", "3.5.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := newTestHandler()
			defer handler.Close()
			root := t.TempDir()
			writeFile(t, root+"/mod.nix", test.src)
			initWithPackages(t, handler, root, packagesFixturePath(t))
			uri := mustURI(t, root+"/mod.nix")
			openDocument(t, handler, uri, test.src)
			got := hoverValue(t, handler, uri, test.src, test.at)
			if !strings.Contains(got, test.want) || test.not != "" && strings.Contains(got, test.not) {
				t.Errorf("hover = %s\nwant %q and not %q", got, test.want, test.not)
			}
		})
	}
}

// A set that this file defines is not a nixpkgs, whatever its name.
func TestOwnSetIsNoPackageSet(t *testing.T) {
	const src = `let myPkgs = { a = 1; }; in { x = myPkgs.htop; }`
	handler := newTestHandler()
	defer handler.Close()
	root := t.TempDir()
	writeFile(t, root+"/mod.nix", src)
	initWithPackages(t, handler, root, packagesFixturePath(t))
	uri := mustURI(t, root+"/mod.nix")
	openDocument(t, handler, uri, src)
	line, char := posOf(t, src, "htop", 0)
	if hover := requestHover(t, handler, uri, line, char+1); hover != nil {
		t.Errorf("hover = %s, want none", hover.Contents.Value)
	}
}
