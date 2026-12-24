package optiondecl

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// extract runs Extract on the first file of a workspace. The files are separated by
// lines such as `== lib/default.nix`.
func extract(t *testing.T, text string) Result {
	t.Helper()
	root := t.TempDir()
	files := map[string]*Source{}
	var first *Source
	for _, part := range strings.Split("\n"+text, "\n== ") {
		name, content, ok := strings.Cut(part, "\n")
		if part == "" {
			continue
		}
		if !ok || first == nil && !strings.HasSuffix(name, ".nix") {
			name, content = "main.nix", part
		}
		tree, err := syntax.Parse([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		src := &Source{Path: filepath.Join(root, filepath.FromSlash(name)), Tree: tree}
		files[src.Path] = src
		if first == nil {
			first = src
		}
	}
	return Extract(first, Workspace{
		Load: func(path string) *Source {
			if src := files[path]; src != nil {
				return src
			}
			return files[filepath.Join(path, "default.nix")]
		},
		Helper: func(name string) (found []*Source) {
			for _, path := range slices.Sorted(maps.Keys(files)) {
				src := files[path]
				names, _ := Helpers(src, map[string]bool{"mkOption": true, "mkEnableOption": true, "mkOpt": true, "/mk-module": true})
				if slices.Contains(names, name) {
					found = append(found, src)
				}
			}
			return found
		},
	})
}

func summary(docs []options.Doc) string {
	var lines []string
	for _, doc := range docs {
		line := strings.Join(doc.Loc, ".") + ": " + doc.Type
		if doc.Default != "" {
			line += " = " + doc.Default
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func TestExtract(t *testing.T) {
	for _, test := range []struct{ name, source, want string }{
		{"path and nested sets", `{ lib, ... }: {
			options.my.a.enable = lib.mkEnableOption "a";
			options.my.b = { port = lib.mkOption { type = lib.types.port; default = 80; }; };
		}`, "my.a.enable: boolean = false\nmy.b.port: 16 bit unsigned integer; between 0 and 65535 (both inclusive) = 80"},
		{"with and inherit", `{ lib, ... }: let inherit (lib) mkOption types; in with lib; {
			options = { my.x = mkOption { type = with types; nullOr (listOf str); default = null; }; my.y = mkEnableOption "y"; };
		}`, "my.x: null or (list of string) = null\nmy.y: boolean = false"},
		{"with a set inside lib", `{ lib, ... }: with lib; with types; { options.my.x = mkOption { type = attrsOf int; }; }`,
			"my.x: attribute set of signed integer"},
		{"mkIf and mkMerge", `{ lib, config, ... }: { options = lib.mkIf config.a (lib.mkMerge [ { my.x = lib.mkEnableOption "x"; } { my.y = lib.mkEnableOption "y"; } ]); }`,
			"my.x: boolean = false\nmy.y: boolean = false"},
		{"names from a let", `{ lib, ... }: let name = "x"; in { options.my.${name}.enable = lib.mkEnableOption name; options."my-${name}".b = lib.mkEnableOption "b"; }`,
			"my-x.b: boolean = false\nmy.x.enable: boolean = false"},
		{"names that are not known", `{ lib, namespace, config, ... }: {
			options.${namespace}.x.enable = lib.mkEnableOption "x";
			options.my."a-${config.b}".enable = lib.mkEnableOption "x";
			options.my.ok = lib.mkEnableOption "ok";
		}`, "my.ok: boolean = false"},
		{"submodules", `{ lib, ... }: with lib; { options.my = {
			users = mkOption { type = types.attrsOf (types.submodule ({ name, ... }: { options.shell = mkOption { type = types.str; default = name; }; })); };
			disks = mkOption { type = with types; listOf (submodule { options = { size = mkOption { type = int; }; }; }); };
		}; }`, "my.disks.*.size: signed integer\nmy.disks: list of (submodule)\nmy.users.<name>.shell: string = name\nmy.users: attribute set of (submodule)"},
		{"a type that contains itself", `{ lib, ... }: let node = lib.types.submodule { options.next = lib.mkOption { type = lib.types.nullOr node; }; }; in {
			options.my.list = lib.mkOption { type = node; };
		}`, "my.list.next: null or (submodule)\nmy.list: submodule"},
		{"enum and either", `{ lib, ... }: { options.my = {
			a = lib.mkOption { type = lib.types.enum [ "x" "y" ]; default = "x"; };
			b = lib.mkOption { type = lib.types.either lib.types.str lib.types.path; };
			c = lib.mkOption { type = myType; };
		}; }`, "my.a: one of \"x\", \"y\" = \"x\"\nmy.b: string or absolute path\nmy.c: myType"},
		{"update", `{ lib, ... }: { options.my.x = lib.mkEnableOption "x" // { default = true; }; }`, "my.x: boolean = true"},
		{"package", `{ lib, pkgs, ... }: { options.my.package = lib.mkPackageOption pkgs "hello" { default = [ "gnu" "hello" ]; }; }`,
			"my.package: package = pkgs.gnu.hello"},
		{"generated sets", `{ lib, ... }: with lib; { options.my = genAttrs [ "a" "b" ] (n: { enable = mkEnableOption n; }) // mapAttrs (n: v: mkOption { type = types.int; default = v; }) { c = 1; }; }`,
			"my.a.enable: boolean = false\nmy.b.enable: boolean = false\nmy.c: signed integer = 1"},
		{"modules of a flake", `{ outputs = { self, nixpkgs }: {
			nixosModules.x = { lib, ... }: { options.my.x = lib.mkEnableOption "x"; };
			nixosConfigurations.h = nixpkgs.lib.nixosSystem { modules = [ ./h.nix ({ lib, ... }: { options.my.y = lib.mkEnableOption "y"; }) ]; };
		}; }`, "my.x: boolean = false\nmy.y: boolean = false"},
		{"modules of another evaluation", `{ lib, ... }: { x = lib.evalModules { modules = [ { options.my.y = lib.mkEnableOption "y"; } ]; }; }`, ""},
		{"not declarations", `{ lib, ... }: { options.my.x = 1; options.my.y = { a = "b"; }; config.options.z.a = lib.mkEnableOption "z"; }`, ""},
		{"a call that is not known", `{ lib, ... }: { options.my = other { a = lib.mkEnableOption "a"; }; }`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := summary(extract(t, test.source).Options); got != test.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, test.want)
			}
		})
	}
}

func TestExtractThroughHelpers(t *testing.T) {
	for _, test := range []struct{ name, source, want string }{
		{"function in another file", `{ myLib, lib, ... }: myLib.mkModule { name = "x"; options = { port = lib.mkOption { type = lib.types.int; default = 1; }; }; }
== lib/default.nix
{ lib }: { mkModule = { name, options ? { }, path ? [ "my" name ] }: { options = lib.setAttrByPath path ({ enable = lib.mkEnableOption name; } // options); }; }`,
			"my.x.enable: boolean = false\nmy.x.port: signed integer = 1"},
		{"dotted path", `{ self, ... }: self.lib.mkModuleEnable { path = "my.programs.git"; }
== lib.nix
{ lib, ... }: { mkModuleEnable = { path, ... }: { options = lib.setAttrByPath (lib.splitString "." path) { enable = lib.mkEnableOption path; }; }; }`,
			"my.programs.git.enable: boolean = false"},
		{"curried option helper", `{ lib, ... }: with lib; with lib.my; { options.my.x = mkOpt types.str "a"; options.my.y = mkBool false; }
== lib/options.nix
{ lib, ... }: with lib; rec { mkOpt = type: default: mkOption { inherit type default; }; mkBool = mkOpt types.bool; }`,
			"my.x: string = \"a\""},
		{"import of a helper", `{ lib, ... }: let mk = import ./mk.nix { inherit lib; }; in { options.my.x = mk "x"; }
== mk.nix
{ lib }: name: { enable = lib.mkEnableOption name; }`, "my.x.enable: boolean = false"},
		{"helper that is an import", `{ myLib, ... }: myLib.mkModule "x"
== lib/default.nix
{ lib }: { mkModule = import ./mk-module.nix { inherit lib; }; }
== lib/mk-module.nix
{ lib }: name: { options.my.${name}.enable = lib.mkEnableOption name; }`, "my.x.enable: boolean = false"},
		{"helper that callPackage makes", `{ myLib, ... }: myLib.mkModule "x"
== lib/default.nix
{ call }: { mkModule = call ./mk-module.nix { }; }
== lib/mk-module.nix
{ lib, prefix ? "my" }: name: { options.my.${name}.enable = lib.mkEnableOption name; options.${prefix}.a = lib.mkEnableOption "a"; }`,
			"my.x.enable: boolean = false"},
		{"helper that callPackageWith makes", `{ myLib, ... }: myLib.mkModule "x"
== lib/default.nix
{ lib }: let self = lib.my; call = lib.callPackageWith (self // { inherit call; }); in { mkModule = call ./mk-module.nix { prefix = "my"; }; }
== lib/mk-module.nix
{ lib, prefix }: name: { options.${prefix}.${name}.enable = lib.mkEnableOption name; }`, "my.x.enable: boolean = false"},
		{"file that calls itself", `{ call, lib, ... }: { options.my.x = call ./a.nix { }; options.my.y = lib.mkEnableOption "y"; }
== a.nix
{ call }: call ./a.nix { }`, "my.y: boolean = false"},
		{"two functions with the name", `{ lib, ... }: { options.my.x = mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = d; }; }
== b.nix
{ lib }: { mkOpt = d: lib.mkOption { default = 2; }; }`, "my.x: "},
		{"two functions, one makes no option", `{ lib, ... }: { options.my.x = mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = d; }; tests.mkOpt = d: "option"; }`, "my.x: signed integer = 1"},
		{"two functions that make sets", `{ lib, ... }: { options.my = mkOpt "x"; }
== a.nix
{ lib }: { mkOpt = n: { ${n} = lib.mkEnableOption n; }; }
== b.nix
{ lib }: { mkOpt = n: { "${n}s" = lib.mkEnableOption n; }; }`, ""},
		{"two functions, one takes other arguments", `{ lib, ... }: { options.my.x = mkOpt { type = lib.types.int; }; }
== a.nix
{ lib }: { mkOpt = { type }: lib.mkOption { inherit type; }; }
== b.nix
{ lib }: { mkOpt = { name, type }: lib.mkOption { inherit type; default = name; }; }
== c.nix
{ lib }: { mkOpt = { }: lib.mkOption { default = 3; }; }`, "my.x: signed integer"},
		{"two functions, the argument is not known", `{ lib, config, ... }: { options.my.x = mkOpt config.y; }
== a.nix
{ lib }: { mkOpt = { type }: lib.mkOption { inherit type; }; }
== b.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = 1; }; }`, "my.x: "},
		{"two functions, the path names a file", `{ lib, ... }: { options.my.x = lib.my.b.mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { default = d; }; }
== b.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; }; }`, "my.x: signed integer"},
		{"two functions with the same source", `{ lib, ... }: { options.my.x = mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = d; }; }
== b.nix
{ lib, ... }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = d; }; }`, "my.x: signed integer = 1"},
		{"two functions, one imported by path", `{ lib, ... }: let my = import ./a.nix { inherit lib; }; in { options.my.x = my.mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { type = lib.types.int; default = d; }; }
== b.nix
{ lib }: { mkOpt = d: lib.mkOption { default = 2; }; }`, "my.x: signed integer = 1"},
		{"argument that is not known", `{ mkModule, config, ... }: mkModule { name = config.x; }
== a.nix
{ lib }: { mkModule = { name }: { options.my.${name}.enable = lib.mkEnableOption name; options.my.all = lib.mkEnableOption "all"; }; }`,
			"my.all: boolean = false"},
		{"default that has a parameter", `{ mkOpt, ... }: { options.my.x = mkOpt 1; }
== a.nix
{ lib }: { mkOpt = n: lib.mkOption { type = lib.types.int; default = n + 1; }; }`, "my.x: signed integer"},
		{"function that never ends", `{ lib, ... }: { options.my.x = mkOpt 1; options.my.y = lib.mkEnableOption "y"; }
== a.nix
{ mkOpt = n: mkOpt (n + 1); }`, "my.y: boolean = false"},
		{"two functions that never end", `{ lib, ... }: { options.my.x = mkOpt 1; options.my.y = lib.mkEnableOption "y"; }
== a.nix
{ mkOpt = n: mkOpt (mkOpt n); }
== b.nix
{ mkOpt = n: [ (mkOpt (n + 1)) (mkOpt n) ]; }`, "my.y: boolean = false"},
		{"function of an input", `{ inputs, ... }: { options.my.x = inputs.other.lib.mkOpt 1; }
== a.nix
{ lib }: { mkOpt = d: lib.mkOption { default = d; }; }`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := summary(extract(t, test.source).Options); got != test.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, test.want)
			}
		})
	}
}

func TestExtractDescribes(t *testing.T) {
	result := extract(t, `{ lib, cfg, ... }: { options.my.x = lib.mkOption {
		type = lib.types.lines;
		default = cfg.y;
		example = lib.literalExpression ''
			a:
			  b
		'';
		description = ''
          Text with ${cfg.name}.

            Indented.
        '';
		readOnly = true;
	}; options.my.all = lib.mkOption args; }`)
	if len(result.Options) != 2 {
		t.Fatalf("got %d options", len(result.Options))
	}
	all, doc := result.Options[0], result.Options[1]
	if !all.DefaultUnknown || strings.Contains(all.Markdown(), "No default") {
		t.Errorf("an option with unknown fields claims to have no default:\n%s", all.Markdown())
	}
	if doc.Default != "cfg.y" || doc.Example == "" || !doc.ReadOnly || doc.Type != `strings concatenated with "\n"` {
		t.Errorf("got %+v", doc)
	}
	if want := "Text with ${cfg.name}.\n\n  Indented."; doc.Description != want {
		t.Errorf("description is %q, want %q", doc.Description, want)
	}
}

func TestPartsAndReads(t *testing.T) {
	result := extract(t, `{ lib, ... }: { options.my.x = lib.mkOption { type = lib.types.submodule ./sub.nix; }; }
== sub.nix
{ lib, ... }: { options.a.b = lib.mkEnableOption "b"; }`)
	if len(result.Parts) != 1 || filepath.Base(result.Parts[0]) != "sub.nix" || len(result.Reads) != 1 {
		t.Errorf("parts %v, reads %v", result.Parts, result.Reads)
	}
	if got, want := summary(result.Options), "my.x.a.b: boolean = false\nmy.x: submodule"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A file can return options for another one to put somewhere. They are no options at the
// top of a configuration then.
func TestFragments(t *testing.T) {
	const fragment = "{ lib, cfg, ... }: { options.a = lib.mkEnableOption \"a\"; config.x = cfg.a; }"
	for _, test := range []struct{ name, source, options, parts string }{
		{"names that no module has", `{ lib, ... }: { options.a = lib.mkEnableOption "a"; manifest = 1; }`, "", ""},
		{"all names of a module", `{ lib, ... }: { _class = "nixos"; _file = "x"; key = "x"; disabledModules = [ ]; imports = [ ]; meta = { }; freeformType = 1; config = { }; options.a = lib.mkEnableOption "a"; }`, "a: boolean = false", ""},
		{"through a function", `{ config, lib, ... }: let get = file: import file { inherit lib; cfg = config.my; }; part = get ./part.nix; in { options.my = { b = part.options; }; config = part.config; }
== part.nix
` + fragment, "my.b.a: boolean = false", "part.nix"},
		{"by name", `{ config, lib, ... }: let part = import ./part.nix { inherit lib; cfg = config.my; }; in { options.my = { inherit (part.options) a; }; }
== part.nix
` + fragment, "my.a: boolean = false", "part.nix"},
		{"without a function", `{ options.my = (import ./part.nix).options; }
== part.nix
{ options.a = (import <nixpkgs/lib>).mkEnableOption "a"; }`, "my.a: boolean = false", "part.nix"},
		{"a module that another one extends", `{ lib, ... }: let part = import ./part.nix { inherit lib; cfg = { }; }; in { options = part.options; }
== part.nix
` + fragment, "a: boolean = false", ""},
		{"a module whose options are documented", `{ lib, ... }: let part = import ./part.nix { inherit lib; cfg = { }; }; in { options.my.c = lib.mkEnableOption "c"; config.docs = part.options; }
== part.nix
` + fragment, "my.c: boolean = false", ""},
	} {
		result := extract(t, test.source)
		if got := summary(result.Options); got != test.options {
			t.Errorf("%s: got options %q, want %q", test.name, got, test.options)
		}
		var parts []string
		for _, path := range result.Parts {
			parts = append(parts, filepath.Base(path))
		}
		if got := strings.Join(parts, " "); got != test.parts {
			t.Errorf("%s: got parts %q, want %q", test.name, got, test.parts)
		}
	}
}

// A common word that is taken for a helper makes the server parse the whole workspace.
func TestHelpers(t *testing.T) {
	tree, err := syntax.Parse([]byte(`{ lib, ... }:
let
  inner = x: lib.mkOption { default = x; };
  passed = x: inner x;
in rec {
  inherit passed;
  outer = x: { options.my = inner x; };
  file = import ./file.nix;
  called = call ./file.nix { };
  data = import ./data.nix;
  far = { name }: other.mkOpt name;
  comment = x: /* mkOption */ "mkOption" + x;
  key = x: { mkOption = x; };
  option = lib.mkOption { apply = x: inner x; };
  module = { config, ... }: { options.x = lib.mkOption { }; };
  viaLet = x: let made = inner x; in if x then { inherit made; } else null;
  merged = x: lib.mkMerge [ (inner x) ];
  type = x: lib.types.submoduleWith { modules = [ ./sub.nix ]; };
  works = x: (lib.evalModules { modules = [ { options.a = inner x; } ]; }).config.a;
  reads = x: let made = inner x; in x + toString 1;
  around = x: { within = y: lib.mkOption { default = y; }; };
}`))
	if err != nil {
		t.Fatal(err)
	}
	got, word := Helpers(&Source{Path: "lib.nix", Tree: tree}, map[string]bool{"mkOption": true, "submoduleWith": true, "mkOpt": true, "/file": true})
	if word != "" {
		t.Errorf("a function with ... is a module, but got %q", word)
	}
	if want := []string{"called", "far", "file", "merged", "outer", "passed", "type", "viaLet", "within"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestHelpersFile(t *testing.T) {
	for source, want := range map[string]string{
		`{ lib }: name: lib.mkOption { }`:                     "/mk",
		`{ lib, name }: { options.x = lib.mkOption; }`:        "/mk",
		`{ lib }: { mkOpt = lib.mkOption; }`:                  "/mk",
		`{ config, lib, ... }: { options.x = lib.mkOption; }`: "",
		`{ config, lib }: { options.x = lib.mkOption; }`:      "/mk",
		`{ lib, ... }: name: lib.mkOption`:                    "/mk",
		`{ options.x = lib.mkOption; }`:                       "",
		`{ lib, ... }: lib.my.mkPlugin lib.mkOption`:          "",
		`final: prev: { mk = x: prev.lib.mkOption { }; }`:     "",
		`x: x`: "",
	} {
		tree, err := syntax.Parse([]byte(source))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("lib", "/mk", "default.nix")
		if _, got := Helpers(&Source{Path: path, Tree: tree}, map[string]bool{"mkOption": true}); got != want {
			t.Errorf("%s: got %q, want %q", source, got, want)
		}
	}
}

// Broken files must not panic or hang.
func TestExtractBrokenSource(t *testing.T) {
	source := `{ lib, ... }: let m = { a, b ? a }: { options.my.${a}.x = lib.mkOption { default = b; }; }; in lib.mkMerge [ (m { a = "k"; }) ]`
	for i := range source {
		tree, err := syntax.Parse([]byte(source[:i] + source[i+1:]))
		if err != nil {
			t.Fatal(err)
		}
		none := func(string) *Source { return nil }
		Extract(&Source{Path: "x.nix", Tree: tree}, Workspace{Load: none, Helper: func(string) []*Source { return nil }})
		Helpers(&Source{Path: "x.nix", Tree: tree}, map[string]bool{"mkOption": true})
	}
}

// A type or a set can contain itself. Following it must end, and leave work for the
// other options of the file.
func TestExtractEndlessValues(t *testing.T) {
	got := summary(extract(t, `{ lib, ... }:
let
  inherit (lib) types;
  value = types.nullOr (types.oneOf [ types.bool types.str (types.attrsOf value) (types.listOf value) ]);
  a = { l = a; m = a; n = a; o = a; p = a; q = a; r = a; s = a; };
in {
  options.my = {
    all = a;
    settings = lib.mkOption { type = value; };
    zoo = lib.mkOption { type = types.str; };
  };
}`).Options)
	if want := "my.settings: types.nullOr (types.oneOf [ types.bool types.str (types.attrsOf value) (types.listOf value) ])\nmy.zoo: string"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestReadsOfMissingFiles(t *testing.T) {
	reads := extract(t, `{ lib, ... }: { options.my = import ./later.nix { inherit lib; }; }`).Reads
	for _, name := range []string{"later.nix", filepath.Join("later.nix", "default.nix")} {
		if !slices.ContainsFunc(reads, func(path string) bool { return strings.HasSuffix(path, string(filepath.Separator)+name) }) {
			t.Errorf("Reads = %v, without %s", reads, name)
		}
	}
}

func TestUnread(t *testing.T) {
	for _, test := range []struct{ name, source, want string }{
		{"all is known", `{ lib, ... }: { imports = [ ./b.nix { options.x = lib.mkOption { }; } ]; options.my.a = lib.mkOption { type = lib.types.attrsOf other; }; }
== b.nix
{ }`, ""},
		{"value", `{ x, ... }: { options.my = { a = x.y; b = { }; }; }`, "my.a"},
		{"dynamic name", `{ x, ... }: { options.my.a.${x} = 1; }`, "my.a"},
		{"dynamic first name", `{ x, ... }: { options.${x}.a = 1; }`, ""},
		{"dynamic first name beside others", `{ lib, x, ... }: { options = { my.a.b = lib.mkOption { }; ${x}.a = 1; }; }`, "my.a"},
		{"update", `{ x, ... }: { options.my.a = { b = { }; } // x; }`, "my.a"},
		{"file that is not there", `{ options.my.a = import ./b.nix; }`, "my.a"},
		{"file that is there", `{ options.my.a = import ./b.nix; }
== b.nix
{ b.c = { }; }`, ""},
		{"in a submodule", `{ lib, x, ... }: { options.my.a = lib.mkOption { type = lib.types.submodule { options.b = x; }; }; }`, ""},
		{"import that is not there", `{ lib, ... }: { imports = [ ./b.nix ]; options.my.a.b = lib.mkOption { }; }`, "my.a"},
		{"import of another flake", `{ lib, inputs, ... }: { imports = [ inputs.x.y ]; options.my.a.b = lib.mkOption { }; }`, "my.a"},
		{"import of this flake", `{ lib, inputs, self, ... }: { imports = [ inputs.self.x self.y ]; options.my.a.b = lib.mkOption { }; }`, ""},
		{"import of nixpkgs", `{ lib, modulesPath, ... }: { imports = [ (modulesPath + "/x.nix") "${modulesPath}/y.nix" ]; options.my.a.b = lib.mkOption { }; }`, ""},
		{"imports of unknown length", `{ lib, x, ... }: { imports = [ ] ++ x; options.my.a.b = lib.mkOption { }; }`, "my.a"},
		{"any setting is allowed", `{ lib, ... }: { freeformType = lib.types.attrs; options.my.a.b = lib.mkOption { }; }`, "my.a"},
	} {
		var got []string
		for _, path := range extract(t, test.source).Unread {
			got = append(got, strings.Join(path, "."))
		}
		if got := strings.Join(got, " "); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}
