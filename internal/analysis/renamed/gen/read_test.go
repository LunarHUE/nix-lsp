package main

import (
	"fmt"
	"strings"
	"testing"
)

// module wraps an imports expression in a NixOS module.
func module(imports string) string {
	return `{ config, lib, ... }: with lib; let old = [ "services" "a" ]; mkGone = name: lib.mkRemovedOptionModule (old ++ [ name ]) "Use ${name}2."; in {
	imports = ` + imports + `;
	options.services.a = { };
}`
}

func TestReadShims(t *testing.T) {
	for _, tt := range []struct{ name, imports, want string }{
		{"renamed", `[ (mkRenamedOptionModule [ "a" "b" ] [ "c" "d.e" ]) ]`, `rename a.b -> c."d.e"`},
		{"through lib", `[ ./x.nix (lib.modules.mkRenamedOptionModule [ "a" "b" ] [ "c" "d" ]) ]`, "rename a.b -> c.d"},
		{"removed", "[ (mkRemovedOptionModule [ \"a\" \"b\" ] ''\n    Gone,\n    sorry.\n  '') ]", "remove a.b: Gone, sorry."},
		{"changed", `[ (mkChangedOptionModule [ "a" "b" ] [ "c" "d" ] (config: 1)) ]`, "change a.b -> c.d"},
		{"merged", `[ (mkMergedOptionModule [ [ "a" "b" ] [ "a" "c" ] ] [ "d" "e" ] (config: 1)) ]`, "change a.b -> d.e; change a.c -> d.e"},
		{"alias", `[ (mkAliasOptionModule [ "a" "b" ] [ "c" "d" ]) ]`, ""},
		{"with, warned about", `[ (mkRenamedOptionModuleWith { from = [ "a" "b" ]; to = [ "c" "d" ]; sinceRelease = 2505; }) ]`, "rename a.b -> c.d"},
		{"with, still silent", `[ (mkRenamedOptionModuleWith { from = [ "a" "b" ]; to = [ "c" "d" ]; sinceRelease = 2605; }) ]`, ""},
		{"local prefix", `[ (mkRenamedOptionModule (old ++ [ "b" ]) (old ++ [ "c" ])) ]`, "rename services.a.b -> services.a.c"},
		{"unknown prefix", `[ (mkRenamedOptionModule (config.x ++ [ "b" "c" ]) [ "c" "d" ]) ]`, "skipped 1"},
		{"local function", `[ (mkGone "b") ] ++ map mkGone [ "c" ]`, "remove services.a.b: Use b2.; remove services.a.c: Use c2."},
		{"map", `map (n: mkRenamedOptionModule [ "a" n ] [ "b" "${n}s" ]) [ "x" "y" ]`, "rename a.x -> b.xs; rename a.y -> b.ys"},
		{"map over a set", `lib.mapAttrsToList (n: v: mkRemovedOptionModule [ "a" n ] v) { x = "one"; y = "two"; }`, "remove a.x: one; remove a.y: two"},
		{"unknown text", `[ (mkRemovedOptionModule [ "a" "b" ] config.text) ]`, "remove a.b: "},
		{"snake case", `lib.hm.deprecations.mkSettingsRenamedOptionModules [ "p" "x" ] [ "p" "x" "settings" ] { } [ "maxItems" { old = "b"; new = [ "c" "d" ]; } ]`,
			"rename p.x.maxItems -> p.x.settings.max_items; rename p.x.b -> p.x.settings.c.d"},
		{"own transform", `lib.hm.deprecations.mkSettingsRenamedOptionModules [ "p" ] [ "p" "s" ] { transform = x: x; } [ "maxItems" ]`, "rename p.maxItems -> p.s.maxItems"},
		{"added to a list", `[ ] ++ (lib.hm.deprecations.mkSettingsRenamedOptionModules [ "p" ] [ "p" "s" ] { } [ "a" ])`, "rename p.a -> p.s.a"},
		{"unknown transform", `lib.hm.deprecations.mkSettingsRenamedOptionModules [ "p" ] [ "p" "s" ] { transform = f; } [ "maxItems" ]`, "skipped 1"},
		{"endless", `let f = x: f x; in f 1`, ""},
		{"in a submodule", `[ ]; options.x = lib.types.submodule { imports = [ (mkRemovedOptionModule [ "a" "b" ] "") ]; }`, "skipped 1"},
	} {
		shims, skipped := readShims([]byte(module(tt.imports)), 2511)
		var got []string
		for _, s := range shims {
			line := s.kind + " " + s.from
			switch s.kind {
			case "remove":
				line += ": " + s.text
			default:
				line += " -> " + s.text
			}
			got = append(got, line)
		}
		// The unused helper in module counts as skipped unless something calls it.
		if n := len(skipped); n > 1 || n == 1 && !strings.Contains(skipped[0], "old ++ [ name ]") {
			got = append(got, fmt.Sprintf("skipped %d", 1))
		}
		if got := strings.Join(got, "; "); got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.want)
		}
	}
}

func TestReadOptions(t *testing.T) {
	src := `{ config, lib, ... }: let name = "x"; in {
	options = { a.b = mkOption { }; c = { d = mkEnableOption ""; } // { e = 1; }; f.g.${name} = 1; };
	options.h = lib.mkOption { };
	config = lib.mkIf config.i.j.enable { k.l = 1; };
	other = setAttrByPath [ "m" "n" ] { };
}`
	var got string
	options := readOptions([]byte(src))
	for _, path := range sortedKeys(options) {
		got += path + map[bool]string{true: " ", false: "? "}[options[path]]
	}
	if want := "a.b c.d c.e f.g h i.j.enable? m.n? "; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
