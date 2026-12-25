package datakeys

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datafile"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const pinJSON = `{"hash": "sha256-x", "version": 1, "list": [], "none": null,
	"a": {"b": {"c": 1}}, "empty": {}, "with space": 1, "hashes": 1}`

func check(t *testing.T, src string) string {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	names := scopes.Analyze(tree)
	reads := names.DataReads(tree)
	var out []string
	for _, f := range Check(tree, names, reads, func(o scopes.Origin) *datafile.File {
		if o.Path != "pin.json" && o.Path != "other.json" {
			return nil
		}
		f, err := datafile.Parse(datafile.JSON, []byte(pinJSON))
		if err != nil {
			t.Fatal(err)
		}
		return f
	}) {
		line := string(tree.Content()[tree.OffsetAt(f.Range.Start):tree.OffsetAt(f.Range.End)]) + ": " + f.Message
		for _, fix := range f.Fixes {
			line += " -> " + fix
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestCheck(t *testing.T) {
	const head = "{ lib, pkgs, n, cond }: let pin = lib.importJSON ./pin.json; in "
	for _, tc := range []struct{ name, src, want string }{
		{"exists", head + `pin.hash + pin.a.b.c + pin."with space"`, ""},
		{"missing", head + `pin.digest`, "digest: `digest` is not in pin.json"},
		{"a slip", head + `pin.hsah`, "hsah: `hsah` is not in pin.json. Did you mean `hash`? -> hash"},
		{"two near names", head + `pin.hashe`, "hashe: `hashe` is not in pin.json. Did you mean `hash` or `hashes`? -> hash -> hashes"},
		{"deeper", head + `pin.a.x.c`, "x: `a.x` is not in pin.json"},
		{"last", head + `pin.a.b.d`, "d: `a.b.d` is not in pin.json"},
		{"direct", `{ lib }: (lib.importJSON ./pin.json).digest`, "digest: `digest` is not in pin.json"},
		{"read by hand", `(builtins.fromJSON (builtins.readFile ./pin.json)).digest`, "digest: `digest` is not in pin.json"},
		{"inherit", head + `{ inherit (pin) hash digest; }`, "digest: `digest` is not in pin.json"},
		{"inherit from a part", head + `{ inherit (pin.a) b x; }`, "x: `a.x` is not in pin.json"},
		{"quoted name", head + `pin."with spce"`, "\"with spce\": `\"with spce\"` is not in pin.json. Did you mean `\"with space\"`? -> \"with space\""},
		{"empty set", head + `pin.empty.x`, "x: `empty.x` is not in pin.json"},
		{"reported once", head + `let a = pin.absent; in a.b.c`, "absent: `absent` is not in pin.json"},
		{"guard on another path", head + `{ t = pin.a ? b; u = pin.absent; }`, "absent: `absent` is not in pin.json"},
		{"assert that needs the key", head + `assert pin.version == 1; pin.absent`, "absent: `absent` is not in pin.json"},

		{"or", head + `pin.digest or null`, ""},
		{"or with parentheses", head + `(pin.digest) or null`, ""},
		{"or on the way", head + `(pin.absent or { }).x`, ""},
		{"test", head + `if pin ? digest then pin.digest else null`, ""},
		{"test elsewhere", head + `{ a = pin ? digest; b = pin.digest; }`, ""},
		{"hasAttr", head + `lib.optionalAttrs (builtins.hasAttr "digest" pin) { x = pin.digest; }`, ""},
		{"hasAttrByPath", head + `lib.optionalAttrs (lib.hasAttrByPath [ "digest" ] pin) { x = pin.digest; }`, ""},
		{"names in a variable", head + `let has = k: builtins.elem k (builtins.attrNames pin); in lib.optional (has "digest") pin.digest`, ""},
		{"test of a part", head + `if pin.a ? x then pin.a.x.y else null`, ""},
		{"depends on the version", head + `if pin.version == 2 then pin.digest else pin.hash`, ""},
		{"depends on it by a name", head + `let new = pin.version == 2; in if new then pin.digest else pin.hash`, ""},
		{"depends on it and", head + `pin.version == 2 && pin.digest == 1`, ""},
		{"depends on it by a library function", head + `lib.optionalString (lib.versionAtLeast pin.version "2") pin.digest`, ""},
		{"depends on an inherited name", head + `let inherit (pin) version; in lib.mkIf (version == 2) pin.digest`, ""},
		{"not a set", head + `pin.hash.x + pin.list.x + pin.none.x`, ""},
		{"merged", `{ lib }: let pin = lib.importJSON ./pin.json // { digest = 1; }; in pin.digest`, ""},
		{"mapped", head + `(lib.mapAttrs (_: v: v) pin).digest`, ""},
		{"computed name", head + `pin.${n}`, ""},
		{"computed name behind", head + `pin.absent.${n}`, ""},
		{"unknown file", `{ lib }: (lib.importJSON ./gone.json).digest`, ""},
		{"parameter", `{ pin }: pin.digest`, ""},
		{"parameter with a default", `{ lib, pin ? lib.importJSON ./pin.json }: pin.digest`, ""},
		{"with", head + `with pin; digest`, ""},
		{"syntax error", head + `pin.digest + `, ""},
	} {
		if got := check(t, tc.src); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// A test of one data file says nothing about another.
func TestCheckOtherFile(t *testing.T) {
	src := `{ lib }: let pin = lib.importJSON ./pin.json; other = lib.importJSON ./other.json; in
	if other.version == 2 then pin.absent else other.absent`
	if got, want := check(t, src), "absent: `absent` is not in pin.json"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestApplies(t *testing.T) {
	for src, want := range map[string]bool{
		"lib.importJSON ./x": true, "importTOML": true, "fromJSON": true, "fromTOML": true, "toJSON x": false, "": false,
	} {
		if Applies([]byte(src)) != want {
			t.Errorf("%q: not %v", src, want)
		}
	}
}
