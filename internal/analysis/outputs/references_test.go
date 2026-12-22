package outputs

import (
	"strings"
	"testing"
)

// TestReferences marks the segments of every reference with [name].
func TestReferences(t *testing.T) {
	flake := func(body string) string { return "{ outputs = { self, nixpkgs, ... }@inputs: " + body + "; }" }
	for _, tc := range []struct{ name, source, want string }{
		{"outputs head", flake("{ a = self.nixosModules.foo; }"), "nixosModules.foo"},
		{"any name for the inputs", "{ outputs = args: args.self.a.b; }", "a.b"},
		{"at name", "{ outputs = { nixpkgs, ... }@args: args.self.a; }", "a"},
		{"head without self", "{ outputs = { nixpkgs }: self.a; }", ""},
		{"another input", flake("nixpkgs.lib.a"), ""},
		{"module argument", "{ self, pkgs, ... }: self.a.b", "a.b"},
		{"inputs argument", "{ inputs, ... }: inputs.self.a.b", "a.b"},
		{"inputs parameter", "inputs: { config, ... }: inputs.self.a", "a"},
		{"another input elsewhere", "{ inputs, ... }: inputs.other.a.b", ""},
		{"outputs argument", "{ outputs, ... }: outputs.homeModules.y", "homeModules.y"},
		{"outputs attribute", "{ self, ... }: self.outputs.a.b", "a.b"},
		{"outputs of inputs.self", "{ inputs, ... }: inputs.self.outputs.a", "a"},
		{"inherited outputs", flake("let inherit (self) outputs; in outputs.a"), "a"},
		{"inherited self", "{ inputs, ... }: let inherit (inputs) self; in self.a", "a"},
		{"builder outputs", "{ outputs ? [ \"out\" ] }: outputs.a", ""},
		{"null default", "{ self ? null }: self.a", "a"},
		{"module behind self", "self: { config, ... }: self.a", "a"},
		{"overlay", "self: super: { a = self.b; }", ""},
		{"overlay in flake", flake("{ overlays.default = self: super: { a = self.b; }; }"), ""},
		{"overlay second", "final: self: self.b", ""},
		{"fixpoint", "lib.fix (self: { a = self.b; })", ""},
		{"fixpoint of modules", "f (self: { config }: self.b)", ""},
		{"plain parameter", "self: { a = self.b; }", ""},
		{"haumea", "{ self, super, root }: self.a", ""},
		{"helper of a library", "{ self, ... }: config: channels: self.overlays", ""},
		{"overlay with the flake", "{ self }: final: prev: self.a", "a"},
		{"helper for a system", "{ self }: system: self.a", "a"},
		{"module with the flake", "{ self, ... }: { config, ... }: self.a", "a"},
		{"let self", "let self = { a = 1; }; in self.a", ""},
		{"let self shadows", flake("let self = { a = 1; }; in self.a"), ""},
		{"rec self", "{ self }: rec { self = 1; a = self.b; }", ""},
		{"free self", "self.a", ""},
		{"metadata", "{ self }: [ self.rev self.inputs.x self.outPath self.lastModified ]", ""},
		{"system variable", "{ self, system }: self.packages.${system}.hello", "packages.*.hello"},
		{"system attribute", "{ self, pkgs }: self.packages.${pkgs.system}.hello", "packages.*.hello"},
		{"system string", "{ self }: self.packages.${\"x86_64-linux\"}.hello", "packages.x86_64-linux.hello"},
		{"computed name", "{ self, n }: self.nixosModules.${n}.x", "nixosModules"},
		{"computed output", "{ self, n }: self.${n}.x", ""},
		{"computed package", "{ self, n }: self.packages.x86_64-linux.${n}", "packages.x86_64-linux"},
		{"default", "{ self }: self.a.b or 1", "a.b"},
		{"parentheses", "{ self }: (self).a", "a"},
		{"inherit", "{ self }: { inherit (self.packages.x86_64-linux) a b; }", "packages.x86_64-linux.a packages.x86_64-linux.b packages.x86_64-linux"},
		{"inherit from self", "{ self }: { inherit (self) a rev; }", "a"},
		{"interpolation", "{ self }: \"${self.a.b}/x\"", "a.b"},
		{"two in order", "{ self }: [ self.a (self.b) ]", "a b"},
		{"nested", "{ self }: self.packages.${self.x}.y", "packages.*.y x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, file := parse(t, tc.source)
			var got []string
			for _, r := range References(tree, file) {
				if len(r.Path) != len(r.Ranges) {
					t.Errorf("%d names, %d ranges", len(r.Path), len(r.Ranges))
				}
				got = append(got, strings.ReplaceAll(strings.Join(r.Path, "."), AnySystem, "*"))
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReferenceAt(t *testing.T) {
	for _, tc := range []struct {
		source, path string // | is the cursor
		segment      int
	}{
		{"{ self }: self.nixos|Modules.foo", "nixosModules.foo", 0},
		{"{ self }: self.nixosModules.f|oo", "nixosModules.foo", 1},
		{"{ self }: self.nixosModules.foo|", "nixosModules.foo", 1},
		{"{ self }: se|lf.nixosModules.foo", "nixosModules.foo", -1},
		{"{ inputs }: inputs.se|lf.a", "a", -1},
		{"{ inputs }: inp|uts.self.a", "", 0},
		{"{ self }: self.out|puts.a", "a", -1},
		{"{ self, s }: self.packages.${|s}.a", "", 0},
		{"{ self, s }: self.packages.${s}.|a", "packages.*.a", 2},
		{"{ self }: { inherit (self.m) a b|; }", "m.b", 1},
		{"{ self }: { inherit (self.|m) a b; }", "m", 0},
		{"{ self, n }: self.m.${|n}", "", 0},
		{"{ self }: { a| = self.b; }", "", 0},
		{"{ self }: self.packages.${self.x|}.y", "x", 0},
		{"{ self }: self.a /* é𝒳| */ .b", "", 0},
	} {
		source := strings.Replace(tc.source, "|", "", 1)
		tree, file := parse(t, source)
		r, segment, ok := ReferenceAt(tree, file, tree.PositionAt(strings.Index(tc.source, "|")))
		got := strings.ReplaceAll(strings.Join(r.Path, "."), AnySystem, "*")
		if ok != (tc.path != "") || got != tc.path || ok && segment != tc.segment {
			t.Errorf("%s: %q segment %d %v, want %q segment %d", tc.source, got, segment, ok, tc.path, tc.segment)
		}
	}
}

func TestReferenceNames(t *testing.T) {
	tree, file := parse(t, "{ self, s }: self.packages.${s}.hello.meta")
	r := References(tree, file)[0]
	for path, want := range map[string]int{
		"packages": 0, "packages.x86_64-linux": 1, "packages.*.hello": 2, "packages.x86_64-linux.hello": 2,
		"packages.foo.hello": -1, "packages.*.other": -1, "packages.*.hello.meta.x": -1,
	} {
		at, ok := r.Names(split(path))
		if ok != (want >= 0) || ok && at != r.Ranges[want] {
			t.Errorf("%s: %v %v, want segment %d", path, at, ok, want)
		}
	}
}
