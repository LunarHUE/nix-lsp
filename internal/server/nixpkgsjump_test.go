package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const pinnedLock = `{"version":7,"root":"root","nodes":{
	"root":{"inputs":{"stable":"nixpkgs_2","nixpkgs":["stable"]}},
	"nixpkgs_2":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","narHash":"sha256-pinned"}}}}`

// openAt opens source, in which | is the cursor, as root/name.
func openAt(t *testing.T, handler *Handler, root, name, source string) (uri string, line, character int) {
	t.Helper()
	offset := strings.Index(source, "|")
	source = strings.Replace(source, "|", "", 1)
	uri = mustURI(t, filepath.Join(root, name))
	openDocument(t, handler, uri, source)
	at := textpos.NewIndex([]byte(source)).RangeAt(offset, offset).Start
	return uri, at.Line, at.Character
}

// jump asks for the definition at the cursor | in source. It answers with the
// places as `file:line`, relative to base.
func jump(t *testing.T, handler *Handler, root, base, name, source string) string {
	t.Helper()
	uri, line, character := openAt(t, handler, root, name, source)
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, positionParams(t, uri, line, character))
	if err != nil {
		t.Fatal(err)
	}
	var locations []Location
	switch result := result.(type) {
	case *Location:
		locations = append(locations, *result)
	case []Location:
		locations = result
	}
	return places(t, base, locations)
}

func places(t *testing.T, base string, locations []Location) string {
	t.Helper()
	var places []string
	for _, l := range locations {
		path, err := vfs.URIToPath(l.URI)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			t.Fatal(err)
		}
		places = append(places, fmt.Sprintf("%s:%d", filepath.ToSlash(rel), l.Range.Start.Line+1))
	}
	return strings.Join(places, " ")
}

// pinTestNixpkgs points handler at the nixpkgs in testdata.
func pinTestNixpkgs(t *testing.T, handler *Handler) (nixpkgs string) {
	t.Helper()
	nixpkgs, err := filepath.Abs("../analysis/nixpkgs/testdata/nixpkgs")
	if err != nil {
		t.Fatal(err)
	}
	handler.storePath = func(narHash, name string) (string, bool) {
		return nixpkgs, narHash == "sha256-pinned" && name == "source"
	}
	return nixpkgs
}

func TestNixpkgsDefinition(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.lock"), pinnedLock)
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "here.nix"), "{ hello = 1; }")
	optionsPath := filepath.Join(t.TempDir(), "options.json")
	writeFile(t, optionsPath, `{"services.web.enable":{"type":"boolean","loc":["services","web","enable"],"declarations":["nixos/modules/services/web.nix"]}}`)
	handler := newTestHandler()
	defer handler.Close()
	nixpkgs := pinTestNixpkgs(t, handler)
	initWithDatasets(t, handler, root, optionsPath, packagesFixturePath(t))

	const (
		hello  = "pkgs/by-name/he/hello/package.nix:1"
		tool   = "pkgs/tools/tool/default.nix:1"
		concat = "lib/strings.nix:8"
		web    = "nixos/modules/services/web.nix:12"
	)
	for i, tc := range []struct{ source, want string }{
		{"{ pkgs, ... }: [ pkgs.he|llo ]", hello},
		{"{ pkgs, ... }: with pkgs; [ to|ol ]", tool},
		{"{ pkgs, ... }: { inherit (pkgs) he|llo; }", hello},
		{"{ pkgs, ... }: let inherit (pkgs) hello; in he|llo", "self:1"},
		{"{ pkgs, ... }: pkgs.python3Packages.reque|sts", "pkgs/development/python-modules/requests/default.nix:1"},
		{"{ python3Packages }: python3Packages.reque|sts", "pkgs/development/python-modules/requests/default.nix:1"},
		{"{ f = { python3Packages }: python3Packages.reque|sts; }", ""},
		{"{ hello }: hel|lo", "self:1"},
		{"{ pkgs, ... }: pkgs.no|ne", ""},
		{"{ pkgs, ... }: pkgs.hello.me|ta", ""},
		{"{ lib, ... }: lib.con|cat", concat},
		{"{ lib, ... }: with lib; con|cat", concat},
		{"{ pkgs, ... }: pkgs.lib.strings.con|cat", concat},
		{"{ lib, ... }: lib.stri|ngs.concat", "lib/strings.nix:1"},
		{"{ lib, ... }: { inherit (lib) con|cat; }", concat},
		{"let lib.concat = 1; in lib.con|cat", "self:1"},
		{"(import ./here.nix).hel|lo", "here"},
		{"{ config, ... }: { services.web.ena|ble = true; }", web},
		{"{ config, ... }: { services.web = { ena|ble = true; }; }", web},
		{"{ config, ... }: config.services.web.ena|ble", web},
		{"{ config, ... }: { services.we|b = { }; }", ""},
		{"f { services.web.ena|ble = true; }", ""},
		{"{ osConfig, ... }: { services.web.ena|ble = true; }", ""},
		{"{ pkgs, ... }: { home.packages = [ ]; services.web.ena|ble = true; }", ""},
		{"{ lib, ... }: { config = lib.mkIf true { home = { a = 1; }; services.web.ena|ble = true; }; }", ""},
		{"{ config, ... }: let home = { a = 1; }; in { services.web.ena|ble = true; }", web},
		{"{ config, ... }: { users.users.me = { home = { }; }; services.web.ena|ble = true; }", web},
		{"{ lib, ... }: \"${lib.con|cat}\"", concat},
		{"{ lib, ... }: l|ib", "self:1"},
	} {
		base, name := nixpkgs, fmt.Sprintf("t%d.nix", i)
		want := tc.want
		switch want {
		case "self:1":
			base, want = root, name+":1"
		case "here":
			base, want = root, "here.nix:1"
		}
		if got := jump(t, handler, root, base, name, tc.source); got != want {
			t.Errorf("%s: %q, want %q", tc.source, got, want)
		}
	}
	for name, want := range map[string]string{
		"home.nix": "", "users/me/home/web.nix": "", "hosts/home-server/web.nix": web, "modules/homepage.nix": web,
	} {
		if got := jump(t, handler, root, nixpkgs, name, "{ config, ... }: { services.web.ena|ble = true; }"); got != want {
			t.Errorf("in %s: %q, want %q", name, got, want)
		}
	}
	// Last, because the open file declares the option for every other file.
	own := "{ config, lib, ... }: { options.services.web.enable = lib.mkOption { }; config.a = config.services.web.ena|ble; }"
	if got := jump(t, handler, root, root, "own.nix", own); got != "own.nix:1" {
		t.Errorf("an option that the file declares: %q", got)
	}
}

// TestNixpkgsAppears checks that nothing about a missing source or an old lock is
// kept.
func TestNixpkgsAppears(t *testing.T) {
	root := t.TempDir()
	lock := filepath.Join(root, "flake.lock")
	writeFile(t, lock, pinnedLock)
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	// Jumps name the real file, and a temporary folder can be a short name or a link.
	store, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestHandler()
	defer handler.Close()
	handler.storePath = func(narHash, _ string) (string, bool) { return filepath.Join(store, narHash), true }
	initWorkspace(t, handler, root)
	const source = "{ pkgs, ... }: pkgs.he|llo"
	if got := jump(t, handler, root, store, "a.nix", source); got != "" {
		t.Errorf("without a source: %q", got)
	}
	for _, hash := range []string{"sha256-pinned", "sha256-newer"} {
		if err := os.CopyFS(filepath.Join(store, hash), os.DirFS("../analysis/nixpkgs/testdata/nixpkgs")); err != nil {
			t.Fatal(err)
		}
		writeFile(t, lock, strings.Replace(pinnedLock, "sha256-pinned", hash, 1))
		sendWatchedFiles(t, handler, []map[string]any{{"uri": mustURI(t, lock), "type": 2}})
		settle(t, handler)
		if got, want := jump(t, handler, root, store, "a.nix", source), hash+"/pkgs/by-name/he/hello/package.nix:1"; got != want {
			t.Errorf("%s: %q, want %q", hash, got, want)
		}
	}
}

func TestNixpkgsDefinitionCancelled(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.lock"), pinnedLock)
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	handler := newTestHandler()
	defer handler.Close()
	nixpkgs := pinTestNixpkgs(t, handler)
	ctx, cancel := context.WithCancel(context.Background())
	handler.storePath = func(string, string) (string, bool) { cancel(); return nixpkgs, true }
	initWorkspace(t, handler, root)
	uri, line, character := openAt(t, handler, root, "a.nix", "{ pkgs, ... }: pkgs.he|llo")
	var params json.RawMessage = positionParams(t, uri, line, character)
	if _, err := handler.Handle(ctx, lsp.MethodTextDocumentDefinition, params); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want the cancellation", err)
	}
}
