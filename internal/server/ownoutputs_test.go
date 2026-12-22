package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// outputsWorkspace has a flake with a second flake in sub.
func outputsWorkspace(t *testing.T) (*Handler, string) {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"flake.nix": `{ outputs = { self, nixpkgs, ... }: {
  packages.x86_64-linux.foo = 1;
  packages.aarch64-linux.foo = 2;
  nixosModules = import ./modules;
  overlays.default = self.overlays.other;
  overlays.other = final: prev: { };
}; }`,
		"modules/default.nix": "{\n  web = ./web.nix;\n  db = 1;\n}",
		"modules/web.nix":     "{ self, ... }: {\n  a = self.packages.${s}.foo;\n  b = self.nixosModules.db;\n}",
		"modules/db.nix":      "{ inputs, pkgs, ... }: {\n  inherit (inputs.self.packages.x86_64-linux) foo;\n}",
		"modules/other.nix":   "{ self, ... }: self.packages.x86_64-linux.bar",
		"broken.nix":          "{ self }: self.packages.x86_64-linux.foo }",
		"sub/flake.nix":       "{ outputs = { self }: {\n  packages.x86_64-linux.foo = 3;\n}; }",
		"sub/use.nix":         "{ self }: self.packages.x86_64-linux.foo",
	} {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	initWorkspace(t, handler, root)
	return handler, root
}

func TestOwnOutputDefinition(t *testing.T) {
	handler, root := outputsWorkspace(t)
	for _, tc := range []struct{ name, source, want string }{
		{"a.nix", "{ self }: self.packages.x86_64-linux.fo|o", "flake.nix:2"},
		{"a.nix", "{ self, s }: self.packages.${s}.fo|o", "flake.nix:2 flake.nix:3"},
		{"a.nix", "{ self }: self.packa|ges", "flake.nix:2"},
		{"a.nix", "{ self }: { inherit (self.nixosModules) we|b; }", "modules/default.nix:2"},
		{"a.nix", "{ inputs }: inputs.self.overlays.oth|er", "flake.nix:6"},
		{"a.nix", "{ inputs }: inputs.se|lf.overlays.other", "flake.nix:1"},
		{"a.nix", "{ self }: self.packages.x86_64-linux.no|ne", ""},
		{"a.nix", "{\n  self }: se|lf.packages", "a.nix:2"},
		{"sub/a.nix", "{ self }: self.packages.x86_64-linux.fo|o", "sub/flake.nix:2"},
		{"sub/a.nix", "{ self }: self.nixosModules.we|b", ""},
	} {
		if got := jump(t, handler, root, root, tc.name, tc.source); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.source, got, tc.want)
		}
	}
	// The buffer wins over the file on disk.
	openDocument(t, handler, mustURI(t, filepath.Join(root, "modules", "default.nix")), "{\n\n\n  web = 1;\n}")
	if got := jump(t, handler, root, root, "b.nix", "{ self }: self.nixosModules.we|b"); got != "modules/default.nix:4" {
		t.Errorf("open buffer: %q", got)
	}
}

func TestOwnOutputReferences(t *testing.T) {
	handler, root := outputsWorkspace(t)
	for _, tc := range []struct {
		source      string
		declaration bool
		want        string
	}{
		{"{ self }: self.packages.x86_64-linux.fo|o", false, "a.nix:1 broken.nix:1 modules/db.nix:2 modules/web.nix:2"},
		{"{ self }: self.packages.x86_64-linux.fo|o", true, "flake.nix:2 a.nix:1 broken.nix:1 modules/db.nix:2 modules/web.nix:2"},
		{"{ self }: { inherit (self.packages.x86_64-linux) fo|o; }", false, "a.nix:1 broken.nix:1 modules/db.nix:2 modules/web.nix:2"},
		{"{ self }: self.overla|ys", false, "a.nix:1 flake.nix:5"},
		{"{ self }: se|lf.overlays", false, "a.nix:1"},
	} {
		uri, line, character := openAt(t, handler, root, "a.nix", tc.source)
		if got := places(t, root, requestReferences(t, handler, uri, line, character, tc.declaration)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.source, got, tc.want)
		}
	}
	uri, line, character := openAt(t, handler, root, "a.nix", "{ self }: self.overla|ys")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := handler.Handle(ctx, lsp.MethodTextDocumentReferences, referenceParamsJSON(t, uri, line, character, false)); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want the cancellation", err)
	}
}

func TestOwnOutputCompletion(t *testing.T) {
	handler, root := outputsWorkspace(t)
	flake := "{ outputs = { self }: {\n  packages.x86_64-linux.foo = 1;\n  lib = { a = 1; b = 2; };\n  c = self.|;\n}; }"
	for _, tc := range []struct{ name, source, want string }{
		{"a.nix", "{ self }: self.|", "nixosModules overlays packages"},
		{"a.nix", "{ self }: self.o|", "overlays"},
		{"a.nix", "{ self }: self.o|ver", "overlays"},
		{"a.nix", "{ self }: {\n  a = self.nixosModules.|\n  b = 1;\n}", "db web"},
		{"a.nix", "{ self, s }: { a = self.packages.${s}.|; }", "foo"},
		{"a.nix", "{ self }: { a = [ self.overlays.| ]; }", "default other"},
		{"a.nix", "{ self }: { inherit (self.nixosModules) d|; }", "db"},
		{"a.nix", "{ self }: self.nothing.|", ""},
		{"a.nix", "{ other }: other.|", ""},
		{"sub/a.nix", "{ self }: self.|", "packages"},
		{"sub/flake.nix", flake, "c lib packages"},
		{"sub/flake.nix", strings.Replace(flake, "self.|;", "self.lib.|", 1), "a b"},
	} {
		uri, line, character := openAt(t, handler, root, tc.name, tc.source)
		var names []string
		if list := requestCompletionList(t, handler, uri, line, character); list != nil {
			for _, item := range list.Items {
				names = append(names, item.Label)
			}
		}
		if got := strings.Join(names, " "); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestNamesFlake(t *testing.T) {
	for source, want := range map[string]bool{
		"{ self, ... }: 1":                      true,
		"{ outputs, ... }: 1":                   true,
		"{ outputs\n}: 1":                       true,
		"{ inputs }: inputs.self.lib":           true,
		"{ outputs = [ \"out\" ]; }":            false,
		"{ outputs\n  = [ \"out\" ]; }":         false,
		"# the package itself\n{ myself = 1; }": false,
	} {
		if got := namesFlake([]byte(source)); got != want {
			t.Errorf("%s: %v, want %v", source, got, want)
		}
	}
}
