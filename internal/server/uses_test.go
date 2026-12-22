package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// usesWorkspace writes files and opens the one with a `|`, which is the cursor.
func usesWorkspace(t *testing.T, files map[string]string) (handler *Handler, root, uri string, line, character int) {
	t.Helper()
	root = t.TempDir()
	cursor := ""
	for name, content := range files {
		if strings.Contains(content, "|") {
			cursor = name
		}
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), strings.Replace(content, "|", "", 1))
	}
	handler = newTestHandler()
	t.Cleanup(handler.Close)
	initWorkspace(t, handler, root)
	uri, line, character = openAt(t, handler, root, filepath.FromSlash(cursor), files[cursor])
	return handler, root, uri, line, character
}

func TestReferencesAcrossFiles(t *testing.T) {
	type files = map[string]string
	const optionModule = "{ lib, config, ... }: {\n options.services.mine.enable = lib.mkOption { };\n}"
	for _, tc := range []struct {
		name  string
		files files
		want  string // without the declaration
		decl  string // the declarations
	}{
		{"attribute", files{
			"lib.nix":   "{\n fo|o = 1;\n bar = 2;\n}",
			"a.nix":     "(import ./lib.nix).foo",
			"b.nix":     "{\n inherit (import ./lib.nix) foo;\n}",
			"c.nix":     "let l = import ./lib.nix; in\n l.foo",
			"d.nix":     "let l = import ./lib.nix; in {\n inherit (l) foo; }",
			"sub/e.nix": "(import ../lib.nix).foo + (import ../lib.nix).bar",
			"no.nix":    "let l = { foo = 1; }; in l.foo + (import ./other.nix).foo",
			"other.nix": "{ foo = 3; }",
		}, "a.nix:1 b.nix:2 c.nix:2 d.nix:2 sub/e.nix:1", "lib.nix:2"},
		{"from a use", files{
			"lib.nix": "{\n foo = 1;\n}",
			"a.nix":   "(import ./lib.nix).fo|o",
			"b.nix":   "\n(import ./lib.nix).foo",
		}, "a.nix:1 b.nix:2", "lib.nix:2"},
		{"function that returns the set", files{
			"lib.nix": "{ pkgs }:\nlet x = 1; in {\n fo|o = x;\n}",
			"a.nix":   "{ pkgs }: (import ./lib.nix { inherit pkgs; }).foo",
			"b.nix":   "{ pkgs }: let l = import ./lib.nix { inherit pkgs; }; in l.foo",
		}, "a.nix:1 b.nix:1", "lib.nix:3"},
		{"nested attribute and default.nix", files{
			"lib/default.nix": "{\n a.b = {\n  c| = 1; }; }",
			"a.nix":           "(import ./lib).a.b.c",
			"b.nix":           "(import ./lib/default.nix).a.c",
			"lib/x.nix":       "(import ./.).a.b.c",
		}, "a.nix:1 lib/x.nix:1", "lib/default.nix:3"},
		{"inherited name", files{
			"lib.nix": "let foo = 1; in {\n inherit fo|o; }",
			"a.nix":   "(import ./lib.nix).foo",
		}, "lib.nix:2 a.nix:1", "lib.nix:1 lib.nix:2"},
		{"shadowed", files{
			"lib.nix": "{\n fo|o = 1; }",
			"a.nix":   "let l = import ./lib.nix; in let l = { foo = 2; }; in l.foo",
			"b.nix":   "let l = import ./lib.nix; in ({ l }: l.foo)",
			"c.nix":   "let l = import ./lib.nix; in\n(let foo = 1; in foo) + l.foo",
		}, "c.nix:2", "lib.nix:2"},
		{"rec", files{
			"lib.nix": "rec {\n fo|o = 1;\n bar = foo; }",
			"a.nix":   "(import ./lib.nix).foo",
		}, "lib.nix:3 a.nix:1", "lib.nix:2"},
		{"rec from a use", files{
			"lib.nix": "rec {\n foo = 1;\n bar = foo; }",
			"a.nix":   "(import ./lib.nix).fo|o",
		}, "a.nix:1 lib.nix:3", "lib.nix:2"},
		{"with and dynamic names", files{
			"lib.nix": "{\n fo|o = 1; }",
			"a.nix":   "with (import ./lib.nix); foo",
			"b.nix":   `let n = "foo"; in (import ./lib.nix).${n}`,
			"c.nix":   "{\n x = (import ./lib.nix).\"foo\"; }",
		}, "c.nix:2", "lib.nix:2"},
		{"same name in two files", files{
			"a/lib.nix": "{\n fo|o = 1; }",
			"b/lib.nix": "{ foo = 1; }",
			"a/use.nix": "(import ./lib.nix).foo",
			"b/use.nix": "(import ./lib.nix).foo",
		}, "a/use.nix:1", "a/lib.nix:2"},
		{"syntax error", files{
			"lib.nix":    "{\n fo|o = 1; }",
			"broken.nix": "{ a = (import ./lib.nix).foo; b = ; }",
			"use.nix":    "(import ./lib.nix).foo",
		}, "broken.nix:1 use.nix:1", "lib.nix:2"},
		{"attribute that no file can reach", files{
			"lib.nix": "f {\n fo|o = 1; }",
			"a.nix":   "(import ./lib.nix).foo",
		}, "", "lib.nix:2"},

		{"argument", files{
			"f.nix": "{ pkgs,\n my|Arg }: myArg",
			"a.nix": "import ./f.nix {\n myArg = 1; }",
			"b.nix": "{ callPackage, myArg }: callPackage ./f.nix {\n inherit myArg; }",
			"c.nix": "final: prev: { f = final.callPackage ./f.nix { myArg = 1; }; }",
			"d.nix": "let args = {\n myArg = 1; }; in import ./f.nix (args // { pkgs = 1; })",
			"e.nix": "import ./g.nix { myArg = ./f.nix; }",
			"g.nix": "{ myArg }: myArg",
			"h.nix": "import ./f.nix { pkgs = { myArg = 1; }; }",
			"i.nix": "import ./f.nix { } { myArg = 1; }",
		}, "f.nix:2 a.nix:2 b.nix:2 c.nix:1 d.nix:2", "f.nix:2"},
		{"second argument", files{
			"f.nix": "{ pkgs }: {\n my|Arg }: 1",
			"a.nix": "import ./f.nix { myArg = 1; } {\n myArg = 1; }",
		}, "a.nix:2", "f.nix:2"},

		{"output from its definition", files{
			"flake.nix":   "{ outputs = { self }: {\n packages.x86_64-linux.fo|o = 1;\n checks.x86_64-linux.foo = self.packages.x86_64-linux.foo;\n}; }",
			"a.nix":       "{ self }: self.packages.x86_64-linux.foo",
			"b.nix":       "{ self }: self.checks.x86_64-linux.foo",
			"sub/a.nix":   "{ self }: self.packages.x86_64-linux.foo",
			"x/flake.nix": "{ outputs = { self }: { }; }",
			"x/a.nix":     "{ self }: self.packages.x86_64-linux.foo",
		}, "a.nix:1 flake.nix:3 sub/a.nix:1", "flake.nix:2"},
		{"output from an imported file", files{
			"flake.nix":     "{ outputs = { self }: { packages.x86_64-linux = import ./pkgs.nix; }; }",
			"pkgs.nix":      "{\n fo|o = 1; }",
			"use/a.nix":     "{ inputs }: inputs.self.packages.x86_64-linux.foo",
			"use/plain.nix": "(import ../pkgs.nix).foo",
		}, "use/a.nix:1 use/plain.nix:1", "pkgs.nix:2"},

		{"option from its declaration", files{
			"mod.nix":  "{ lib, config, ... }:\nlet cfg = config.services.mine; in {\n options.services.mine.ena|ble = lib.mkOption { };\n config = lib.mkIf cfg.enable {\n };\n}",
			"set.nix":  "{ ... }: {\n services.mine.enable = true; }",
			"set2.nix": "{ lib, ... }: {\n config = lib.mkMerge [ (lib.mkIf true {\n  services.mine = { enable = true; }; }) ]; }",
			"read.nix": "{ config, ... }: {\n x.y = config.services.mine.enable; }",
			"no.nix":   "{ ... }: { users.x = f { services.mine.enable = true; }; services.other.enable = true; }",
			"home.nix": "{ ... }: { users.x = { ... }: { services.mine.enable = true; }; }",
		}, "mod.nix:4 read.nix:2 set.nix:2 set2.nix:3", "mod.nix:3"},
		{"option from a read", files{
			"mod.nix":  optionModule,
			"set.nix":  "{\n services.mine.enable = true; }",
			"read.nix": "{ config, ... }: {\n x.y = config.services.mine.ena|ble; }",
		}, "read.nix:2 set.nix:2", "mod.nix:2"},
		{"option from a definition", files{
			"mod.nix":  optionModule,
			"set.nix":  "{\n services.mine.ena|ble = true; }",
			"read.nix": "{ config, ... }: {\n x.y = config.services.mine.enable; }",
		}, "read.nix:2 set.nix:2", "mod.nix:2 set.nix:2"},
		{"option with one name", files{
			"mod.nix": "{ lib, ... }: {\n options.servi|ces = lib.mkOption { }; }",
			"set.nix": "{ ... }: { services.mine.enable = true; }",
		}, "", "mod.nix:2"},
		{"option that nobody declares", files{
			"set.nix":  "{ ... }: {\n services.mine.ena|ble = true; }",
			"read.nix": "{ config, ... }: {\n x.y = config.services.mine.enable; }",
		}, "", "set.nix:2"},

		{"path", files{
			"a.nix":         "{ imports = [ ./mo|d.nix ]; }",
			"b.nix":         "import ./mod.nix",
			"sub/c.nix":     "{ x = ../mod.nix; }",
			"mod.nix":       "{ }",
			"sub/mod.nix":   "{ }",
			"sub/other.nix": "import ./mod.nix",
		}, "a.nix:1 b.nix:1 sub/c.nix:1", "mod.nix:1"},
		{"file", files{
			"mod/default.nix": "|{ }",
			"a.nix":           "{ imports = [ ./mod ]; }",
			"b.nix":           "import ./mod/default.nix",
		}, "a.nix:1 b.nix:1", "mod/default.nix:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, root, uri, line, character := usesWorkspace(t, tc.files)
			got := requestReferences(t, handler, uri, line, character, false)
			if got := places(t, root, got); got != tc.want {
				t.Errorf("uses: %q, want %q", got, tc.want)
			}
			all := " " + places(t, root, requestReferences(t, handler, uri, line, character, true)) + " "
			for _, want := range strings.Fields(tc.decl) {
				if strings.Count(all, " "+want+" ") != 1 {
					t.Errorf("with the declaration: %q, want %q in it once", all, want)
				}
			}
		})
	}
}

func TestReferencesPreferTheBuffer(t *testing.T) {
	handler, root, uri, line, character := usesWorkspace(t, map[string]string{
		"lib.nix": "{\n fo|o = 1; }",
		"a.nix":   "(import ./lib.nix).foo",
		"b.nix":   "1",
	})
	openDocument(t, handler, mustURI(t, filepath.Join(root, "a.nix")), "1")
	openDocument(t, handler, mustURI(t, filepath.Join(root, "b.nix")), "\n\n(import ./lib.nix).foo")
	openDocument(t, handler, mustURI(t, filepath.Join(root, "new.nix")), "\n(import ./lib.nix).foo")
	if got := places(t, root, requestReferences(t, handler, uri, line, character, false)); got != "b.nix:3 new.nix:2" {
		t.Errorf("got %q", got)
	}
}

func TestOptionDefinition(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"{ config, ... }: { x.y = config.services.mine.ena|ble; }", "mod.nix:2"},
		{"{ config, ... }: let cfg = config.services.mine; in { x.y = cfg.ena|ble; }", "mod.nix:2"},
		{"{ services.mine.ena|ble = true; }", "mod.nix:2"},
		{"{ config, ... }: { x.y = config.services.mi|ne.enable; }", ""},
		{"{ config }: config.services.other.ena|ble", ""},
	} {
		handler, root, _, _, _ := usesWorkspace(t, map[string]string{
			"mod.nix": "{ lib, ... }: {\n options.services.mine = { enable = lib.mkOption { }; }; }",
			"use.nix": tc.source,
		})
		if got := jump(t, handler, root, root, "use.nix", tc.source); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestReferencesAcrossFilesCancelled(t *testing.T) {
	handler, _, uri, line, character := usesWorkspace(t, map[string]string{
		"lib.nix": "{ fo|o = 1; }",
		"a.nix":   "(import ./lib.nix).foo",
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := handler.Handle(ctx, lsp.MethodTextDocumentReferences, referenceParamsJSON(t, uri, line, character, false))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// Rename works in one file, so it must not touch a name that other files read.
func TestRenameKeepsOtherFilesWorking(t *testing.T) {
	for _, source := range []string{
		"{ fo|o = 1; }",
		"rec { fo|o = 1; bar = foo; }",
		"rec { foo = 1; bar = fo|o; }",
	} {
		handler, _, uri, line, character := usesWorkspace(t, map[string]string{
			"lib.nix": source,
			"a.nix":   "(import ./lib.nix).foo",
		})
		if got, err := askAt(t, handler, lsp.MethodTextDocumentRename, uri, line, character, "new"); err == nil && got != "null" {
			t.Errorf("%s: renamed: %s", source, got)
		}
	}
	// The set keeps the name that others read.
	handler, _, uri, line, character := usesWorkspace(t, map[string]string{
		"lib.nix": "let fo|o = 1; in { inherit foo; }",
		"a.nix":   "(import ./lib.nix).foo",
	})
	if got, err := askAt(t, handler, lsp.MethodTextDocumentRename, uri, line, character, "new"); err != nil || !strings.Contains(got, "foo = new") {
		t.Errorf("exported variable: %s %v", got, err)
	}
}

func TestHasName(t *testing.T) {
	for content, want := range map[string]bool{
		"enable": true, "a.enable = 1": true, `"enable"`: true, "enableX.enable": true,
		"": false, "enableX": false, "x-enable enable' enable_": false, "xenable": false,
	} {
		if got := hasName([]byte(content), "enable"); got != want {
			t.Errorf("%q: %v", content, got)
		}
	}
}

func TestCodeHasNames(t *testing.T) {
	source := []byte("# mine\n{ a.\"b\" = 1; description = \"other words\"; }")
	for name, want := range map[string]bool{"a": true, "b": true, "mine": false, "other": false} {
		if got := codeHasNames(source, syntax.Lex(source), []string{"a", name}); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestCodeSelects(t *testing.T) {
	for source, want := range map[string]bool{
		"self.a.b": true, "self.a.\"b\".c": true, "{ inherit (self.a) c b; }": true, "{ inherit (f (g x)) b; }": true,
		"{ b = 1; }": false, "{ inherit b; }": false, "{ inherit (a) c; b = 1; }": false, "\"a.b\"": false,
	} {
		if got := codeSelects([]byte(source), syntax.Lex([]byte(source)), "b"); got != want {
			t.Errorf("%s: %v", source, got)
		}
	}
}
