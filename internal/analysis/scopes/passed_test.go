package scopes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// describePassed is describe with the parts that matter between files.
func describePassed(o Origin) string {
	switch {
	case o.Kind == OriginPath:
		return "path " + o.Path
	case o.Kind == OriginPackages && o.Input != "":
		return "input " + o.Input + " " + describe(o)
	}
	return describe(o)
}

// passFixed answers for the names that the callers in these tests agree on.
func passFixed(p Parameter) Origin {
	if p.Args > 0 {
		return Origin{}
	}
	for name, o := range map[string]Origin{
		"cfg":        {Kind: OriginConfig, Rest: []string{"flock", "k3s"}},
		"root":       {Kind: OriginPath, Path: "/work"},
		"stablePkgs": {Kind: OriginPackages, Input: "nixpkgs-stable"},
	} {
		if len(p.Path) > 0 && p.Path[0] == name {
			return o.Select(p.Path[1:]...)
		}
	}
	return Origin{}
}

func TestOriginOfParameter(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"formal", "{ cfg, ... }: cfg.role", "config flock.k3s.role"},
		{"attribute of the whole argument", "args@{ ... }: args.cfg.role", "config flock.k3s.role"},
		{"simple parameter", "ctx: ctx.cfg.role", "config flock.k3s.role"},
		{"through a local name", "{ cfg, ... }: let c = cfg; in c.role", "config flock.k3s.role"},
		{"package set", "{ stablePkgs }: stablePkgs.htop", "input nixpkgs-stable packages htop"},
		{"second argument", "x: { cfg }: cfg.role", "unknown"},
		{"shadowed", "{ cfg }: let cfg = { }; in cfg.role", "unknown"},
		{"of an inner function", "{ x }: { f = { cfg }: cfg.role; }.f", "function"},
		{"nobody passes it", "{ other }: other.role", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyze(t, tc.src)
			if got := describePassed(f.WithPassed(passFixed).Origin(innermost(f))); got != tc.want {
				t.Errorf("%s\n got %s\nwant %s", tc.src, got, tc.want)
			}
			if o := f.Origin(innermost(f)); o.Kind == OriginConfig || o.Kind == OriginPath {
				t.Errorf("the file itself was changed: %s", describePassed(o))
			}
		})
	}
}

func TestArgumentOrigin(t *testing.T) {
	const config = "{ config, ... }: let cfg = config.flock.k3s; in "
	tests := []struct {
		name, src, path, want string
		inside                bool
	}{
		{"attribute", config + "{ x = cfg; }", "x", "config flock.k3s", false},
		{"inherited", config + "{ inherit cfg; }", "cfg", "config flock.k3s", false},
		{"inherited from a set", "{ config, ... }: { inherit (config.flock) k3s; }", "k3s", "config flock.k3s", false},
		{"right side wins", config + "{ x = 1; } // { x = cfg; }", "x", "config flock.k3s", false},
		{"left side", config + "{ x = cfg; } // { y = 1; }", "x", "config flock.k3s", false},
		{"a right side that nobody knows", config + "{ x = cfg; } // other", "x", "unknown", false},
		{"path", "{ x = ./lib; }", "x", "path lib", false},
		{"path in a copy", "{ x = \"${./lib}/a\"; }", "x", "unknown", false},
		{"the set itself", "{ x = ./lib; }", "", "set", true},
		{"missing", "{ y = 1; }", "x", "unknown", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyze(t, tc.src)
			// innermost stops at the let
			argument := innermost(f)
			for argument.Kind() == "let_expression" {
				argument = syntax.Unwrap(argument.ChildByFieldName("body"))
			}
			o, inside := f.ArgumentOrigin(argument, strings.Fields(tc.path))
			if got := describePassed(o); got != tc.want || inside != tc.inside {
				t.Errorf("%s\n got %s, inside %v\nwant %s, inside %v", tc.src, got, inside, tc.want, tc.inside)
			}
		})
	}
}

func TestOriginInput(t *testing.T) {
	outputs := func(body string) string { return "{ outputs = { self, nixpkgs, ... }@inputs: " + body + "; }" }
	tests := []struct{ name, src, want string }{
		{"the project's", outputs("nixpkgs.legacyPackages.x.htop"), "packages htop"},
		{"another input", outputs("inputs.stable.legacyPackages.x.htop"), "input stable packages htop"},
		{"input of an input", outputs("inputs.home.inputs.nixpkgs.legacyPackages.x.htop"), "input home/nixpkgs packages htop"},
		{"imported", outputs("(import inputs.stable { }).htop"), "input stable packages htop"},
		{"imported, no nixpkgs", outputs("(import inputs.home { }).htop"), "import inputs.home/1 htop"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyze(t, tc.src).WithInputs(Inputs{Own: true, Nixpkgs: func(input string) bool { return input == "stable" }})
			_, o, _ := newWalker(f).step(attrsetOrigin(syntax.Unwrap(f.body)).set, "outputs")
			body := syntax.Unwrap(o.Expr.ChildByFieldName("body"))
			if got := describePassed(f.Origin(body)); got != tc.want {
				t.Errorf("%s\n got %s\nwant %s", tc.src, got, tc.want)
			}
		})
	}
}

func TestBuiltPaths(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"literal", `./. + "/lib/a.nix"`, "lib/a.nix"},
		{"parameter", `{ root }: root + "/lib/a.nix"`, "/work/lib/a.nix"},
		{"in a string", `{ root }: "${root}/lib/a.nix"`, "/work/lib/a.nix"},
		{"a chain", `{ root }: root + "/lib" + "/a.nix"`, "/work/lib /work/lib/a.nix"},
		{"the name goes on", `{ root }: root + "/lib" + "-b"`, ""},
		{"the name goes on with a value", `{ root, x }: "${root}/lib${x}"`, ""},
		{"text around it", `{ root }: "cat ${root}/a.nix; ls"`, "/work/a.nix"},
		{"out of the store copy", `{ root }: "${root}/../a.nix"`, ""},
		{"runtime string", `{ dir }: "${dir}/run"`, ""},
		{"not a path", `{ cfg }: cfg + "/run"`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, tc.src)
			var got []string
			for _, built := range analyze(t, tc.src).WithPassed(passFixed).BuiltPaths(tree) {
				got = append(got, built.Path)
			}
			if got := strings.Join(got, " "); got != tc.want {
				t.Errorf("%s\n got %q\nwant %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestParameterAt(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"{ a, ... }: a.b.c", "0 a.b.c"},
		{"ctx: ctx.a", "0 a"},
		{"{ a, ... }@ctx: ctx.a", "0 a"},
		{"x: { a }: a.b", "1 a.b"},
		{"ctx: let inherit (ctx) a; in a.b", "0 a.b"},
		{"{ a }: (f a).b", ""},
		{"{ a }: { g = a: a.b; }.g", ""},
		{"{ pkgs }: pkgs.a", ""},
		{"{ a }: (a // { }).b", ""},
		{"let a = a; in a.b", ""},
	} {
		f := analyze(t, tc.src)
		p, ok := f.ParameterAt(innermost(f))
		got := ""
		if ok {
			got = fmt.Sprint(p.Args, " ", strings.Join(p.Path, "."))
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestResolveArgument(t *testing.T) {
	for _, tc := range []struct {
		src, path string
		at        string // the text of the place, or what goes on
		names     string
	}{
		{"{ a = { b = 1; c = 2; }; }", "a", "a", "b c"},
		{"{ a = { b = 1; c = 2; }; }", "a.b", "b", ""},
		{"{ a.b = 1; a.c = 2; }", "a.c", "a.c", ""},
		{"{ a = 1; } // { a = { x = 1; }; }", "a", "a", "x"},
		{"{ a = 1; } // { b = 1; }", "a", "a", ""},
		{"{ a = 1; } // other", "a", "", ""},
		{"{ a = 1; } // { ${n} = 1; }", "a", "", ""},
		{"other // { a = 1; }", "a", "a", ""},
		{"{ a = 1; }", "b", "", ""},
		{"{ a = f 1; }", "a.b", "", ""},
		{"{ x }: x // { a = 1; }", "b", "passed x.b", ""},
		{"{ x, ... }@args: { a = 1; } // args", "a", "", ""},
		{"{ x }: { inherit x; }", "x", "x", ""},
		{"{ x }: { inherit x; }", "x.y", "passed x.y", ""},
		{"{ a = import ./a.nix; }", "a.b", "import b", ""},
		{"let s = { a = 1; }; in s", "", "s", "a"},
		{"{ a = 1; }", "", "{ a = 1; }", "a"},
	} {
		f := analyze(t, tc.src)
		n := innermost(f)
		var path []string
		if tc.path != "" {
			path = strings.Split(tc.path, ".")
		}
		p, ok := f.ResolveArgument(n, path)
		got := ""
		switch {
		case !ok:
		case p.Here:
			got = textAt(tc.src, p.Range)
		case p.Passed != nil:
			got = "passed " + strings.Join(p.Passed.Path, ".")
		case p.Import.Kind == OriginImport:
			got = "import " + strings.Join(p.Import.Rest, ".")
		}
		if got != tc.at || strings.Join(p.Names, " ") != tc.names {
			t.Errorf("%s at %q: got %q with %v, want %q with %q", tc.src, tc.path, got, p.Names, tc.at, tc.names)
		}
	}
}
