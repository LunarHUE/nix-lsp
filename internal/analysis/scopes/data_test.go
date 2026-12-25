package scopes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestDataOrigin(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{ lib }: ▮lib.importJSON ./x.json▮`, "JSON x.json"},
		{`{ lib }: ▮lib.importTOML ../x.toml▮`, "TOML ../x.toml"},
		{`{ lib }: ▮lib.trivial.importJSON ./x.json▮`, "JSON x.json"},
		{`{ pkgs }: ▮pkgs.lib.importJSON ./x.json▮`, "JSON x.json"},
		{`{ lib }: with lib; ▮importJSON ./x.json▮`, "JSON x.json"},
		{`{ lib }: let inherit (lib) importJSON; in ▮importJSON ./x.json▮`, "JSON x.json"},
		{`{ lib }: ▮./x.json |> lib.importJSON▮`, "JSON x.json"},
		{`▮builtins.fromJSON (builtins.readFile ./x.json)▮`, "JSON x.json"},
		{`▮builtins.fromTOML (builtins.readFile ./x.toml)▮`, "TOML x.toml"},
		{`▮fromTOML (builtins.readFile ./x.toml)▮`, "TOML x.toml"},
		{`with builtins; ▮fromJSON (readFile ./x.json)▮`, "JSON x.json"},
		{`let inherit (builtins) fromJSON readFile; in ▮fromJSON (readFile ./x.json)▮`, "JSON x.json"},
		{`let text = builtins.readFile ./x.json; in ▮builtins.fromJSON text▮`, "JSON x.json"},
		{`let file = ./x.json; in ▮builtins.fromJSON (builtins.readFile file)▮`, "JSON x.json"},
		{`{ lib }: let load = lib.importJSON; pin = load ./x.json; in ▮pin.a.b▮`, "JSON x.json a b"},
		{`{ lib }: let pin = lib.importJSON ./x.json; in ▮pin."a b"▮`, "JSON x.json a b"},
		{`{ lib }: let inherit (lib.importJSON ./x.json) a; in ▮a.b▮`, "JSON x.json a b"},
		{`{ lib }: let a = { pin = lib.importJSON ./x.json; }; in ▮a.pin.b▮`, "JSON x.json b"},
		{`{ lib }: let root = ./..; in ▮lib.importJSON (root + "/a/x.json")▮`, "JSON ../a/x.json"},
		{`{ lib }: let root = ./..; in ▮lib.importJSON "${root}/a/x.json"▮`, "JSON ../a/x.json"},
		{`{ lib }: ▮lib.importJSON "${./.}/x.json"▮`, "JSON x.json"},
		{`{ lib }: ▮lib.importJSON /etc/x.json▮`, "JSON /etc/x.json"},
		{`{ lib, root }: ▮lib.importJSON (root + "/x.json")▮`, "JSON /ws/x.json"},
		{`{ lib, pin }: ▮pin.a▮`, "JSON /ws/pin.json a"},

		{`{ lib, file }: ▮lib.importJSON file▮`, ""},
		{`{ lib }: ▮lib.importJSON "${./.}/../x.json"▮`, ""},
		{`{ lib, n }: ▮lib.importJSON "${./.}/${n}.json"▮`, ""},
		{`{ lib, n }: ▮lib.importJSON ./${n}.json▮`, ""},
		{`{ lib, n }: ▮lib.importJSON (./. + "/${n}.json")▮`, ""},
		{`{ lib }: ▮lib.importJSON "/etc/x.json"▮`, ""},
		{`{ lib }: ▮lib.importJSON <nixpkgs/x.json>▮`, ""},
		{`{ lib }: ▮lib.importJSON (./x.json).a▮`, ""},
		{`{ lib }: ▮lib.importJSON▮`, ""},
		{`{ other }: ▮other.importJSON ./x.json▮`, ""},
		{`{ lib }: ▮lib.fromJSON ./x.json▮`, ""},
		{`▮builtins.importJSON ./x.json▮`, ""},
		{`▮builtins.fromJSON ./x.json▮`, ""},
		{`▮builtins.fromJSON (builtins.readFile ./x.json + "")▮`, ""},
		{`▮builtins.readFile ./x.json▮`, ""},
		{`{ lib }: let pin = lib.importJSON ./x.json; in ▮pin.a or 1▮`, ""},
		{`{ lib }: let pin = lib.importJSON ./x.json // { }; in ▮pin.a▮`, ""},
		{`{ lib, n }: let pin = lib.importJSON ./x.json; in ▮pin.${n}▮`, ""},
		{`{ lib }: let pin = lib.importJSON ./x.json; in ▮pin.a ./y▮`, ""},
		{`{ lib }: let pin = lib.importJSON pin.a; in ▮pin.a▮`, ""},
		{`let builtins = { }; in ▮builtins.fromJSON (builtins.readFile ./x.json)▮`, ""},
	} {
		start, end := strings.Index(tc.in, "▮"), strings.LastIndex(tc.in, "▮")-len("▮")
		tree, err := syntax.Parse([]byte(strings.ReplaceAll(tc.in, "▮", "")))
		if err != nil {
			t.Fatal(err)
		}
		file := Analyze(tree).WithPassed(func(p Parameter) Origin {
			switch strings.Join(p.Path, ".") {
			case "root":
				return Origin{Kind: OriginPath, Path: "/ws"}
			case "pin.a":
				return Origin{Kind: OriginData, Path: "/ws/pin.json", Rest: []string{"a"}}
			}
			return Origin{}
		})
		o := file.Origin(tree.ExpressionSpanning(start, end))
		got := ""
		if o.Kind == OriginData {
			format := "JSON"
			if o.TOML {
				format = "TOML"
			}
			got = strings.TrimSpace(fmt.Sprintf("%s %s %s", format, o.Path, strings.Join(o.Rest, " ")))
		}
		if got != tc.want {
			t.Errorf("%s: %q (kind %d), want %q", tc.in, got, o.Kind, tc.want)
		}
	}
}

func TestDataAbroad(t *testing.T) {
	o := Origin{Kind: OriginData, Path: "../x.toml", TOML: true, Rest: []string{"a"}}.Abroad("/ws/nix")
	if want := (Origin{Kind: OriginData, Path: "/ws/x.toml", TOML: true, Rest: []string{"a"}}); !o.Same(want) {
		t.Errorf("got %+v", o)
	}
	json := o
	json.TOML = false
	if o.Same(json) {
		t.Error("a file read as JSON is the same as one read as TOML")
	}
	if got := o.Select("b").Rest; len(got) != 2 {
		t.Errorf("selected %q", got)
	}
}
