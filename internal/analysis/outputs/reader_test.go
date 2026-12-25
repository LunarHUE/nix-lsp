package outputs

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// lister lists the directories of files like builtins.readDir.
func lister(files map[string]string) ReadDir {
	return func(dir string) (map[string]string, bool) {
		found := map[string]string{}
		for name := range files {
			rest, ok := strings.CutPrefix(name, filepath.ToSlash(dir)+"/")
			if !ok {
				continue
			}
			if first, _, deeper := strings.Cut(rest, "/"); deeper {
				found[first] = "directory"
			} else {
				found[first] = "regular"
			}
		}
		return found, len(found) > 0
	}
}

func located(r *Reader, path string) string {
	found, known := r.Locate(split(path))
	var got []string
	for _, at := range found {
		got = append(got, fmt.Sprintf("%s:%d", strings.TrimPrefix(at.Path, "/w/"), at.Range.Start.Line+1))
	}
	if len(got) == 0 && !known {
		return "?"
	}
	return strings.Join(got, " ")
}

// "?" is an output that may exist, and "" one that does not.
func TestReaderFollowsMerges(t *testing.T) {
	const merge = `{ lib }: sources:
let
  owners = builtins.groupBy (entry: entry.name) (lib.concatMap (set: map (name: { inherit name; }) (lib.attrNames set.checks)) sources);
  collisions = lib.filterAttrs (_: entries: lib.length entries > 1) owners;
in
if lib.attrNames collisions != [ ] then throw "twice"
else lib.foldl' (merged: set: merged // set.checks) { } sources`
	const gather = `{ self, lib, pkgs, system, ci }:
let
  mergeChecks = import ../lib/merge.nix { inherit lib; };
  ctx = { inherit self lib pkgs system; };
  load = source: path:
    let result = import path ctx;
    in if result ? checks && builtins.isAttrs result.checks && !(lib.isDerivation result.checks) then {
      inherit source;
      inherit (result) checks;
    } else { inherit source; checks = result; };
  local = builtins.readDir ./.;
  files = lib.filter (name: local.${name} == "regular" && lib.hasSuffix ".nix" name && !(lib.elem name [ "default.nix" "vm.nix" ])) (lib.attrNames local);
  discovered = map (name: load "nix/checks/${name}" (./. + "/${name}")) files;
  packaged = [
    { source = "app"; checks = builtins.removeAttrs (import ../app.nix { inherit lib; }) [ "helper" ]; }
    { source = "ci"; inherit (ci) checks; }
  ];
  all = mergeChecks (packaged ++ discovered);
in { checks = assert lib.assertMsg (all != { }) "none"; all; }`
	files := map[string]string{
		"/w/flake.nix": flakeOf(`nixpkgs.lib.recursiveUpdate (flake-utils.lib.eachDefaultSystem (system: let
  pkgs = import nixpkgs { inherit system; };
  ci = import ./nix/ci.nix { inherit pkgs; };
  sets = import ./nix/checks { inherit self system pkgs ci; inherit (pkgs) lib; };
in {
  packages = rec {
    tool = 1;
  } // ci.packages // pkgs.lib.optionalAttrs (system == "x86_64-linux") {
    image = 2;
  } // pkgs.lib.optionalAttrs pkgs.stdenv.isLinux {
    vm = 3;
  };
  inherit (sets) checks;
})) {
  packages.x86_64-linux = import ./nix/iso.nix (inputs // { inherit self; });
}`),
		"/w/nix/ci.nix":             "{ pkgs }: {\n packages = {\n  ci-tools = 1; };\n checks = {\n  shell = 1; }; }",
		"/w/nix/iso.nix":            "{ self, nixpkgs }: let x = 1; in {\n iso = 1; }",
		"/w/nix/lib/merge.nix":      merge,
		"/w/nix/app.nix":            "{ lib }: let sel = {\n go-app = 1; }; in lib.mapAttrs (n: v: v) sel // {\n helper = 1;\n go-lint = 1; }",
		"/w/nix/checks/default.nix": gather,
		"/w/nix/checks/vm.nix":      "{ }: { vm-test = 1; }",
		"/w/nix/checks/pins.nix":    "{ self, lib, ... }: {\n checks.pins = 1;\n checks.parity = 1; }",
		"/w/nix/checks/docs.nix":    "{ lib, system, ... }: {\n docs = 1; } // lib.optionalAttrs (system == \"x86_64-linux\") {\n fmt = 1; } // lib.mapAttrs' (role: n: lib.nameValuePair \"rev-${role}\" n) self.nodes",
		"/w/nix/checks/names.nix":   "{ ... }: builtins.listToAttrs (map (p: { name = \"${p}-lint\"; value = 1; }) [ \"ui\" ])",
		"/w/nix/checks/notes.txt":   "",
	}
	r := NewReader("/w/flake.nix", opener(t, files), lister(files))
	for path, want := range map[string]string{
		"packages.*.tool":                 "flake.nix:7",
		"packages.*.ci-tools":             "nix/ci.nix:3",
		"packages.x86_64-linux.image":     "flake.nix:9",
		"packages.aarch64-linux.image":    "",
		"packages.*.image":                "flake.nix:9",
		"packages.*.vm":                   "flake.nix:11",
		"packages.*.iso":                  "nix/iso.nix:2",
		"packages.x86_64-linux.iso":       "nix/iso.nix:2",
		"packages.aarch64-linux.iso":      "",
		"packages.*.none":                 "",
		"checks.x86_64-linux.pins":        "nix/checks/pins.nix:2",
		"checks.*.parity":                 "nix/checks/pins.nix:3",
		"checks.x86_64-linux.docs":        "nix/checks/docs.nix:2",
		"checks.x86_64-linux.fmt":         "nix/checks/docs.nix:3",
		"checks.aarch64-linux.fmt":        "",
		"checks.x86_64-linux.go-app":      "nix/app.nix:2",
		"checks.x86_64-linux.go-lint":     "nix/app.nix:4",
		"checks.x86_64-linux.helper":      "",
		"checks.x86_64-linux.shell":       "nix/ci.nix:5",
		"checks.x86_64-linux.vm-test":     "",
		"checks.x86_64-linux.rev-control": "?",
		"checks.x86_64-linux.default":     "",
	} {
		if got := located(r, path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	if _, known := r.Locate(split("checks.x86_64-linux.ui-lint")); !known {
		t.Error("ui-lint: listToAttrs has it")
	}
}

func TestReaderUncertain(t *testing.T) {
	for _, tc := range []struct{ name, outputs, path, want string }{
		{"condition nobody knows, both sides", "if nixpkgs ? a then { a = 1; } else { a = 2; }", "a", "?"},
		{"condition nobody knows, one side", "if nixpkgs ? a then {\na = 1; } else { }", "a", "flake.nix:2"},
		{"known condition", "if true then { a = 1; } else {\na = 2; }", "a", "flake.nix:1"},
		{"maybe replaced", "{ a = 1; } // nixpkgs.lib.optionalAttrs (nixpkgs ? b) { a = 2; }", "a", "?"},
		{"replaced for sure", "{ a = 1; } // nixpkgs.lib.optionalAttrs true {\na = 2; }", "a", "flake.nix:2"},
		{"replaced by nothing", "{ a = 1; } // nixpkgs.lib.optionalAttrs false { a = 2; }", "a", "flake.nix:1"},
		{"computed name that fits", "{ a-x = 1; } // { ${\"a-${nixpkgs.y}\"} = 2; }", "a-x", "?"},
		{"computed name that cannot fit", "{ a-x = 1; } // { ${\"b-${nixpkgs.y}\"} = 2; }", "a-x", "flake.nix:1"},
		{"fold over something unknown", "nixpkgs.lib.foldl' (a: b: a // b) { } [ {\na = 1; } nixpkgs.x ]", "a", "?"},
		{"fold", "nixpkgs.lib.foldl' (a: b: a // b) { } [ {\na = 1; } { b = 1; } ]", "a", "flake.nix:2"},
		{"later wins", "nixpkgs.lib.foldl' (a: b: a // b) { } [ { a = 1; } {\na = 1; } ]", "a", "flake.nix:2"},
		{"mergeAttrsList", "nixpkgs.lib.mergeAttrsList [ {\na = 1; } { b = 1; } ]", "a", "flake.nix:2"},
		{"optional in a list", "nixpkgs.lib.mergeAttrsList ([ {\na = 1; } ] ++ nixpkgs.lib.optional nixpkgs.x { b = 1; })", "a", "?"},
		{"filtered out", "nixpkgs.lib.filterAttrs (n: v: n != \"a\") { a = 1; b = 2; }", "a", ""},
		{"filtered in", "nixpkgs.lib.filterAttrs (n: v: n != \"a\") { a = 1;\nb = 2; }", "b", "flake.nix:2"},
		{"or", "{ x = { }.a or {\nb = 1; }; }", "x.b", "flake.nix:2"},
		{"missing file", "{ a = 1; } // import ./gone.nix", "a", "?"},
		{"a file that reads itself", "import ./loop.nix", "a", "?"},
		{"attribute of a call", "{ m = (import ./f.nix { v = {\nz = 1; }; }).out; }", "m.z", "flake.nix:2"},
		{"no such name", "{ a = 1; }", "b", ""},
	} {
		files := map[string]string{
			"/w/flake.nix": flakeOf(tc.outputs),
			"/w/loop.nix":  "import ./loop.nix",
			"/w/f.nix":     "{ v }: { out = v; }",
		}
		if got := located(NewReader("/w/flake.nix", opener(t, files), lister(files)), tc.path); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
