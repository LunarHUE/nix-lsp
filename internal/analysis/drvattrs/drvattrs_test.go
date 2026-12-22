package drvattrs

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// load parses a source with one '|' at the cursor.
func load(t *testing.T, src string) (*syntax.Tree, *scopes.File, syntax.Position) {
	t.Helper()
	offset := strings.IndexByte(src, '|')
	if offset < 0 {
		t.Fatalf("no cursor in %q", src)
	}
	tree, err := syntax.Parse([]byte(src[:offset] + src[offset+1:]))
	if err != nil {
		t.Fatal(err)
	}
	return tree, scopes.Analyze(tree), tree.PositionAt(offset)
}

func TestAt(t *testing.T) {
	tests := []struct {
		name, src string
		// want is the builder and the path, or "" for no answer. A '*' marks a
		// position on a name.
		want string
		set  string
	}{
		{"select from pkgs", `{ pkgs }: pkgs.stdenv.mkDerivation { pna|me = "a"; src = 1; }`, "mkDerivation pname*", "src"},
		{"formal stdenv", `{ stdenv }: stdenv.mkDerivation { pname = "a"; bui|ldInputs = [ ]; }`, "mkDerivation buildInputs*", "pname"},
		{"end of a name", `{ stdenv }: stdenv.mkDerivation { pname| = "a"; }`, "mkDerivation pname*", ""},
		{"finalAttrs", `{ stdenv }: stdenv.mkDerivation (finalAttrs: { ver|sion = "1"; })`, "mkDerivation version*", ""},
		{"finalAttrs with let", `{ stdenv }: stdenv.mkDerivation (f: let v = "1"; in { ver|sion = v; })`, "mkDerivation version*", ""},
		{"rec", `{ stdenv }: stdenv.mkDerivation rec { ver|sion = "1"; }`, "mkDerivation version*", ""},
		{"other stdenv", `{ llvmPackages }: llvmPackages.stdenv.mkDerivation { ver|sion = "1"; }`, "mkDerivation version*", ""},
		{"stdenv with changes", `{ stdenv }: (stdenv.override { cc = 1; }).mkDerivation { ver|sion = "1"; }`, "mkDerivation version*", ""},
		{"overrideCC", `{ stdenv, overrideCC }: (overrideCC stdenv 1).mkDerivation { ver|sion = "1"; }`, "mkDerivation version*", ""},
		{"nested set", `{ stdenv }: stdenv.mkDerivation { pname = "a"; meta = { lic|ense = 1; homepage = 2; }; }`, "mkDerivation meta.license*", "homepage"},
		{"dotted path", `{ stdenv }: stdenv.mkDerivation { meta.lic|ense = 1; meta.homepage = 2; }`, "mkDerivation meta.license*", "homepage"},
		{"start of a dotted path", `{ stdenv }: stdenv.mkDerivation { me|ta.license = 1; src = 2; }`, "mkDerivation meta*", "src"},
		{"meta over with", `{ stdenv, lib }: stdenv.mkDerivation { meta = with lib; { lic|ense = 1; }; }`, "mkDerivation meta.license*", ""},
		{"meta with an update", `{ stdenv, lib }: stdenv.mkDerivation { meta = old // { lic|ense = 1; }; }`, "mkDerivation meta.license*", ""},
		{"optional attributes", `{ stdenv, lib }: stdenv.mkDerivation ({ a = 1; } // lib.optionalAttrs true { doC|heck = 1; })`, "mkDerivation doCheck*", ""},
		{"value", `{ stdenv }: stdenv.mkDerivation { pname = "a|b"; }`, "mkDerivation pname", ""},
		{"value in a let", `{ stdenv }: stdenv.mkDerivation { pname = let a = "a|b"; in a; }`, "mkDerivation pname", ""},
		{"let name in a value", `{ stdenv }: stdenv.mkDerivation { pname = let sr|c = 1; in src; }`, "mkDerivation pname", ""},
		{"inherit", `{ stdenv, src }: stdenv.mkDerivation { inherit sr|c; }`, "mkDerivation src*", ""},
		{"inherit from", `{ stdenv, x }: stdenv.mkDerivation { inherit (x) sr|c version; }`, "mkDerivation src*", "version"},
		{"blank", `{ stdenv }: stdenv.mkDerivation { pname = 1; | }`, "mkDerivation ", "pname"},
		{"fetcher inside", `{ stdenv, fetchFromGitHub }: stdenv.mkDerivation { src = fetchFromGitHub { ow|ner = "a"; repo = "b"; }; }`, "fetchFromGitHub owner*", "repo"},
		{"name of the fetcher", `{ stdenv, fetchFromGitHub }: stdenv.mkDerivation { src = fetch|FromGitHub { }; }`, "mkDerivation src", ""},
		{"with pkgs", `pkgs: with pkgs; mkShell { pack|ages = [ ]; }`, "mkShell packages*", ""},
		{"no scope yet", `buildGoModule { vendor|Hash = null; }`, "buildGoModule vendorHash*", ""},
		{"versioned go", `{ buildGo124Module }: buildGo124Module { vendor|Hash = null; }`, "buildGoModule vendorHash*", ""},
		{"rust platform", `{ rustPlatform }: rustPlatform.buildRustPackage { cargo|Hash = ""; }`, "buildRustPackage cargoHash*", ""},
		{"python set", `{ python3Packages }: python3Packages.buildPythonPackage { pyp|roject = true; }`, "buildPythonPackage pyproject*", ""},
		{"python pkgs", `{ python3 }: python3.pkgs.buildPythonApplication { pyp|roject = true; }`, "buildPythonApplication pyproject*", ""},
		{"python with", `{ python3 }: with python3.pkgs; buildPythonApplication { pyp|roject = true; }`, "buildPythonApplication pyproject*", ""},
		{"imported pkgs", `let pkgs = import <nixpkgs> { }; in pkgs.buildNpmPackage { npm|Flags = [ ]; }`, "buildNpmPackage npmFlags*", ""},
		{"inherited builder", `{ pkgs }: let inherit (pkgs) buildGoModule; in buildGoModule { vendor|Hash = null; }`, "buildGoModule vendorHash*", ""},
		{"inherited from an argument", `{ python3Packages }: let inherit (python3Packages) buildPythonPackage; in buildPythonPackage { pyp|roject = true; }`, "buildPythonPackage pyproject*", ""},
		{"changed builder", `{ pkgs }: let buildGoModule = pkgs.buildGoModule.override { go = 1; }; in buildGoModule { vendor|Hash = null; }`, "buildGoModule vendorHash*", ""},
		{"alias", `{ pkgs }: let build = pkgs.buildGoModule; in build { vendor|Hash = null; }`, "buildGoModule vendorHash*", ""},
		{"alias of stdenv", `{ pkgs }: let stdenv = pkgs.clangStdenv; in stdenv.mkDerivation { ver|sion = 1; }`, "mkDerivation version*", ""},
		{"overlay", `final: prev: { a = final.callPackage ({ stdenv }: stdenv.mkDerivation { ver|sion = 1; }) { }; }`, "mkDerivation version*", ""},
		{"overrideAttrs with a set", `{ hello }: hello.overrideAttrs { pat|ches = [ ]; }`, "overrideAttrs patches*", ""},
		{"overrideAttrs with old", `{ hello }: hello.overrideAttrs (old: { pat|ches = [ ]; })`, "overrideAttrs patches*", ""},
		{"overrideAttrs with final", `{ hello }: hello.overrideAttrs (final: prev: { pat|ches = [ ]; })`, "overrideAttrs patches*", ""},
		{"overridePythonAttrs", `{ x }: x.overridePythonAttrs (old: { dis|abledTests = [ ]; })`, "buildPythonPackage disabledTests*", ""},
		{"runCommand", `{ runCommand }: runCommand "a" { native|BuildInputs = [ ]; } "true"`, "runCommand nativeBuildInputs*", ""},
		{"runCommandLocal", `{ pkgs }: pkgs.runCommandLocal "a" { native|BuildInputs = [ ]; } ""`, "runCommand nativeBuildInputs*", ""},
		{"writeShellApplication", `{ pkgs }: pkgs.writeShellApplication { te|xt = ""; }`, "writeShellApplication text*", ""},
		{"pipe", `{ stdenv }: { ver|sion = 1; } |> stdenv.mkDerivation`, "mkDerivation version*", ""},

		{"unknown builder", `{ foo }: foo.build { ver|sion = 1; }`, "", ""},
		{"not a call", `{ ver|sion = 1; }`, "", ""},
		{"first argument of runCommand", `{ runCommand }: runCommand { na|me = 1; }`, "", ""},
		{"shadowed by a function", `let buildGoModule = args: args; in buildGoModule { vendor|Hash = null; }`, "", ""},
		{"shadowed by a call", `{ callPackage }: let buildGoModule = callPackage ./x.nix { }; in buildGoModule { vendor|Hash = null; }`, "", ""},
		{"shadowed in a rec set", `rec { fetchurl = args: args; a = fetchurl { ur|l = 1; }; }`, "", ""},
		{"shadowed stdenv", `let stdenv = { mkDerivation = x: x; }; in stdenv.mkDerivation { ver|sion = 1; }`, "", ""},
		{"pkgs for a system", `let pkgs = nixpkgsFor.${system}; nixpkgsFor = f (s: import nixpkgs { }); in pkgs.mkShell { pack|ages = [ ]; }`, "mkShell packages*", ""},
		{"packages of a system", `nixpkgs.legacyPackages.${system}.mkShell { pack|ages = [ ]; }`, "mkShell packages*", ""},
		{"local packages of a system", `{ nixpkgs }: let pkgsFor = f (s: import nixpkgs { }); in pkgsFor.${system}.mkShell { pack|ages = [ ]; }`, "mkShell packages*", ""},
		{"computed function", `{ pkgs, x }: pkgs.${x} { ur|l = 1; }`, "", ""},
		{"pkgs with a default", `{ args }: let pkgs = args.pkgs or (import <nixpkgs> { }); in pkgs.mkShell { pack|ages = [ ]; }`, "mkShell packages*", ""},
		{"pkgs of a test machine", `{ config, ... }: let pkgs = config.nodes.machine.nixpkgs.pkgs; in pkgs.runCommand "a" { bui|ldInputs = [ ]; } ""`, "runCommand buildInputs*", ""},
		{"local name for a computed value", `{ x, y }: let fetchurl = x.${y}; in fetchurl { ur|l = 1; }`, "", ""},
		{"computed select from a local set", `{ y }: let pkgs = { a = 1; }.${y}; in pkgs.fetchurl { ur|l = 1; }`, "", ""},
		{"shadowed pkgs", `let pkgs = { fetchurl = x: x; }; in pkgs.fetchurl { ur|l = 1; }`, "", ""},
		{"alias of itself", `let a = b; b = a; in a { ur|l = 1; }`, "", ""},
		{"builtin fetchurl", `builtins.fetchurl { ur|l = 1; }`, "", ""},
		{"inherited builtin", `let inherit (builtins) fetchurl; in fetchurl { ur|l = 1; }`, "", ""},
		{"with builtins", `with builtins; fetchurl { ur|l = 1; }`, "", ""},
		{"other mkShell", `{ devshell }: devshell.mkShell { pack|ages = 1; }`, "", ""},
		{"haskell set", `{ haskellPackages }: haskellPackages.mkDerivation { pna|me = 1; }`, "", ""},
		{"haskell file", `{ mkDerivation, base, lib }: mkDerivation { pna|me = "a"; version = "1"; license = lib.licenses.mit; }`, "", ""},
		{"set in a list", `{ stdenv }: stdenv.mkDerivation { x = [ { na|me = 1; } ]; }`, "", ""},
		{"argument of another call", `{ stdenv, f }: stdenv.mkDerivation { x = f { na|me = 1; }; }`, "", ""},
		{"computed name", `{ stdenv, k }: stdenv.mkDerivation { ${k} = { na|me = 1; }; }`, "", ""},
		{"function value", `{ stdenv }: stdenv.mkDerivation { x = y: { na|me = 1; }; }`, "", ""},
		{"empty file", `|`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Pipe cases hold a '|>' after the cursor, so the first '|' is right.
			call, ok := At(load(t, tt.src))
			got := ""
			if ok {
				got = call.Builder + " " + strings.Join(call.Path, ".")
				if call.OnName {
					got += "*"
				}
			}
			if got != tt.want {
				t.Fatalf("At = %q, want %q", got, tt.want)
			}
			if set := strings.Join(call.Set, " "); set != tt.set {
				t.Errorf("Set = %q, want %q", set, tt.set)
			}
		})
	}
}

func TestSlotAt(t *testing.T) {
	const head = "{ stdenv, lib }:\nstdenv.mkDerivation (finalAttrs: {\n  pname = \"a\";\n"
	tests := []struct{ name, src, want, prefix, set string }{
		{"blank", head + "  |\n})\n", "mkDerivation ", "", "pname"},
		{"blank between", head + "  |\n  src = 1;\n})\n", "mkDerivation ", "", "pname src"},
		{"half name", head + "  buildI|\n})\n", "mkDerivation ", "buildI", "pname"},
		{"half name between", head + "  buildI|\n  src = 1;\n  meta = { };\n})\n", "mkDerivation ", "buildI", "pname src meta"},
		{"half name, file cut off", head + "  buildI|", "mkDerivation ", "buildI", "pname"},
		{"inside a name", head + "  sr|c = 1;\n})\n", "mkDerivation ", "sr", "pname"},
		{"blank in meta", head + "  meta = {\n    homepage = 1;\n    |\n  };\n})\n", "mkDerivation meta", "", "homepage"},
		{"half name in meta", head + "  meta = {\n    lic|\n    homepage = 1;\n  };\n})\n", "mkDerivation meta", "lic", "homepage"},
		{"after a dot", head + "  meta.|\n})\n", "mkDerivation meta", "", ""},
		{"after a dot between", head + "  meta.homepage = 1;\n  meta.|\n  src = 1;\n})\n", "mkDerivation meta", "", "homepage"},
		{"dotted half name", head + "  meta.li|\n})\n", "mkDerivation meta", "li", ""},
		{"empty set", "{ mkShell }: mkShell { | }", "mkShell ", "", ""},
		{"no space", "{ mkShell }: mkShell {|}", "mkShell ", "", ""},
		{"after a comment", "{ mkShell }: mkShell { # hi\n | }", "mkShell ", "", ""},
		{"with pkgs", "{ pkgs }: with pkgs; mkShell { pack| }", "mkShell ", "pack", ""},
		{"fetcher in a half-typed file", head + "  src = fetchurl {\n    ur|\n  };\n  other\n})", "fetchurl ", "ur", ""},
		{"no closing brackets", "{ pkgs }: pkgs.mkShell {\n  name = 1;\n  pa|", "mkShell ", "pa", "name"},
		{"overrideAttrs", "{ a }: a.overrideAttrs (old: { pat| })", "overrideAttrs ", "pat", ""},
		{"runCommand", `{ runCommand }: runCommand "a" { nat| } ""`, "runCommand ", "nat", ""},

		{"license", head + "  meta.license = lib.licenses.mi|;\n})\n", "mkDerivation meta.license", "mi", ""},
		{"blank license", head + "  meta = {\n    license = lib.licenses.|\n  };\n})\n", "mkDerivation meta.license", "", ""},
		{"license without semicolon", head + "  meta = {\n    license = lib.licenses.mi|\n    homepage = 1;\n  };\n})\n", "mkDerivation meta.license", "mi", ""},
		{"license list", head + "  meta.license = with lib.licenses; [ mit as| ];\n})\n", "mkDerivation meta.license", "as", ""},
		{"license under with", head + "  meta.license = with lib.licenses; gp|;\n})\n", "mkDerivation meta.license", "gp", ""},

		{"set of a license", head + "  meta.license = { sp| };\n})\n", "", "", ""},
		{"after a dot of a license", head + "  meta.license.|\n})\n", "", "", ""},
		{"license without its set", head + "  meta.license = mi|;\n})\n", "", "", ""},
		{"licenses elsewhere", head + "  pname = lib.licenses.mi|;\n})\n", "", "", ""},
		{"value", head + "  src = fo|;\n})\n", "", "", ""},
		{"string", head + "  src = \"a; |\";\n})\n", "", "", ""},
		{"comment", head + "  # bui|\n})\n", "", "", ""},
		{"block comment", head + "  /* { | */\n})\n", "", "", ""},
		{"let", head + "  src = let a = 1; | in a;\n})\n", "", "", ""},
		{"with", head + "  src = with lib; |a;\n})\n", "", "", ""},
		{"inherit", head + "  inherit sr|;\n})\n", "", "", ""},
		{"formals", "{ | stdenv }: stdenv.mkDerivation { }", "", "", ""},
		{"other set", "{ f }: f { | }", "", "", ""},
		{"interpolation", head + "  src = \"${|}\";\n})\n", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, file, pos := load(t, tt.src)
			slot, ok := SlotAt(tree, file, pos)
			got := ""
			if ok {
				got = slot.Builder + " " + strings.Join(slot.Path, ".")
			}
			if got != tt.want {
				t.Fatalf("SlotAt = %q, want %q", got, tt.want)
			}
			if !ok {
				return
			}
			if set := strings.Join(slot.Set, " "); slot.Prefix != tt.prefix || set != tt.set {
				t.Errorf("prefix %q set %q, want %q and %q", slot.Prefix, set, tt.prefix, tt.set)
			}
			start, end := tree.OffsetAt(slot.Replace.Start), tree.OffsetAt(slot.Replace.End)
			if word := string(tree.Content()[start:end]); !strings.HasPrefix(word, tt.prefix) || tree.OffsetAt(pos) != start+len(tt.prefix) {
				t.Errorf("Replace covers %q", word)
			}
		})
	}
}

func TestHover(t *testing.T) {
	tests := []struct {
		builder, path string
		want          []string // empty for no answer
	}{
		{"mkDerivation", "buildInputs", []string{"**buildInputs**", "`list of packages`", "Default: `[ ]`", "```nix\nbuildInputs = "}},
		{"mkDerivation", "meta", []string{"license"}},
		{"mkDerivation", "meta.license", []string{"lib.licenses"}},
		{"buildGoModule", "vendorHash", []string{"required"}},
		{"buildGoModule", "preBuild", []string{"build phase"}},
		{"buildGoModule", "doCheck", []string{"Go tests", "Default: `true`"}},
		{"buildGoModule", "env.CGO_ENABLED", []string{"C code"}},
		{"buildRustPackage", "cargoLock.lockFile", []string{"Cargo.lock"}},
		{"fetchFromGitHub", "owner", []string{"required"}},
		{"fetchFromGitHub", "meta.homepage", []string{"home page"}},
		{"overrideAttrs", "patches", []string{"patch phase"}},
		{"writeShellApplication", "derivationArgs.preBuild", []string{"build phase"}},
		{"runCommand", "nativeBuildInputs", []string{"PATH"}},

		{"mkDerivation", "vendorHash", nil},
		{"mkDerivation", "env.CGO_ENABLED", nil},
		{"mkDerivation", "meta.license.x", nil},
		{"mkDerivation", "nope", nil},
		{"mkDerivation", "", nil},
		{"runCommand", "preBuild", nil},
		{"writeShellApplication", "buildInputs", nil},
		{"nope", "buildInputs", nil},
	}
	for _, tt := range tests {
		var path []string
		if tt.path != "" {
			path = strings.Split(tt.path, ".")
		}
		text, ok := Hover(tt.builder, path)
		if ok != (tt.want != nil) {
			t.Errorf("Hover(%s, %s) = %v", tt.builder, tt.path, ok)
		}
		for _, want := range tt.want {
			if !strings.Contains(text, want) {
				t.Errorf("Hover(%s, %s) lacks %q:\n%s", tt.builder, tt.path, want, text)
			}
		}
	}
}

func TestComplete(t *testing.T) {
	tests := []struct {
		builder, path, prefix string
		set                   []string
		want, without         string
	}{
		{"mkDerivation", "", "preB", nil, "preBuild preBuildPhases", ""},
		{"mkDerivation", "", "preB", []string{"preBuild"}, "preBuildPhases", ""},
		{"mkDerivation", "meta", "ho", nil, "homepage", ""},
		{"mkDerivation", "meta.license", "mpl", nil, "mpl10 mpl11 mpl20 mplus", ""},
		{"buildGoModule", "", "vendor", nil, "vendorHash", ""},
		{"buildGoModule", "", "doCh", nil, "doCheck", ""},
		{"fetchFromGitHub", "", "re", nil, "repo rev", ""},
		{"mkDerivation", "", "vendor", nil, "", ""},
		{"mkDerivation", "pname", "", nil, "", ""},
		{"nope", "", "", nil, "", ""},
	}
	for _, tt := range tests {
		var path []string
		if tt.path != "" {
			path = strings.Split(tt.path, ".")
		}
		var got []string
		for _, attr := range Complete(tt.builder, path, tt.prefix, tt.set) {
			got = append(got, attr.Name)
			if attr.Type == "" {
				t.Errorf("%s has no type", attr.Name)
			}
		}
		want := strings.Fields(tt.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("Complete(%s, %s, %q) = %v, want %v", tt.builder, tt.path, tt.prefix, got, want)
		}
	}
	for _, attr := range Complete("buildGoModule", nil, "vendorHash", nil) {
		if !attr.Required {
			t.Error("vendorHash is not marked as required")
		}
	}
}

// The hover shows an example as a binding, and a default as an expression. Dots stand
// for what is left out.
func TestExamplesParse(t *testing.T) {
	for _, builder := range strings.Fields(`mkDerivation overrideAttrs buildGoModule buildRustPackage buildNpmPackage
		buildPythonPackage mkShell runCommand runCommandWith writeShellApplication fetchurl fetchzip fetchpatch
		fetchgit fetchFromGitHub fetchFromGitea fetchFromCodeberg fetchFromGitLab fetchFromSourcehut fetchPypi
		fetchCrate fetchsvn fetchhg`) {
		for _, path := range [][]string{nil, {"meta"}, {"passthru"}, {"env"}, {"cargoLock"}} {
			for _, attr := range Complete(builder, path, "", nil) {
				for _, expr := range []string{attr.Example, attr.Default} {
					if expr == "" {
						continue
					}
					tree, err := syntax.Parse([]byte("{ a = " + strings.ReplaceAll(expr, "...", "") + "; }"))
					if err != nil || tree.Root().HasError() {
						t.Errorf("%s: %s %s: %q does not parse", builder, strings.Join(path, "."), attr.Name, expr)
					}
				}
			}
		}
	}
}
