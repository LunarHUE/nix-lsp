package scopes

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// innermost returns the expression a test source is about: the file's value with
// every wrapper and function header stripped.
func innermost(f *File) syntax.Node {
	expr := syntax.Unwrap(f.body)
	for expr.Kind() == "function_expression" {
		expr = syntax.Unwrap(expr.ChildByFieldName("body"))
	}
	return expr
}

func describe(o Origin) string {
	rest := strings.Join(o.Rest, ".")
	switch o.Kind {
	case OriginValue:
		if o.Expr.IsZero() {
			return "set"
		}
		return "function"
	case OriginGlobal:
		return "global " + o.Name
	case OriginImport:
		return strings.TrimSpace(fmt.Sprintf("import %s/%d %s", o.Expr.Text(), o.Args, rest))
	case OriginPackages:
		return strings.TrimSpace("packages " + rest)
	case OriginConfig:
		return strings.TrimSpace("config " + rest)
	}
	return "unknown"
}

func TestOrigin(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"set", "{ a = 1; }", "set"},
		{"function", "let f = x: x; in f", "function"},
		{"number", "1", "unknown"},
		{"empty file", "", "unknown"},
		{"applied function", "(x: { a = 1; }) 1", "set"},
		{"curried function half applied", "(x: y: { }) 1", "function"},
		{"global", "import", "global import"},
		{"global through builtins", "builtins.map", "global map"},
		{"inherited global", "let inherit (builtins) import; in import ./x.nix", "import ./x.nix/0"},
		{"legacy let", "let { body = import ./x.nix; }", "import ./x.nix/0"},

		{"import", "import ./x.nix", "import ./x.nix/0"},
		{"import with parens", "(import (./x.nix)).a.b", "import ./x.nix/0 a.b"},
		{"import applied", "(import ./x.nix { } 1).a", "import ./x.nix/2 a"},
		{"builtins.import", "builtins.import ./x.nix", "import ./x.nix/0"},
		{"import through a pipe", "./x.nix |> import", "import ./x.nix/0"},
		{"import through a backward pipe", "import <| ./x.nix", "import ./x.nix/0"},
		{"lambda through a pipe", "./x.nix |> (p: import ./y.nix)", "import ./y.nix/0"},
		{"alias of an import", "let a = b; b = import ./x.nix; in a.c", "import ./x.nix/0 c"},
		{"attribute of an import applied", "(import ./x.nix).f 1", "unknown"},
		{"callPackage", "pkgs.callPackage ./x.nix { }", "import ./x.nix/1"},
		{"nested callPackage", "pkgs.python3Packages.callPackage ./x.nix { }", "import ./x.nix/1"},
		{"callPackage formal", "{ callPackage }: callPackage ./x.nix { }", "import ./x.nix/1"},
		{"callPackage from with", "with pkgs; callPackage ./x.nix { }", "import ./x.nix/1"},

		// TestDefinitionIgnoresNestedImport: an import inside a larger expression
		// is not what the expression evaluates to.
		{"import as an argument", "f (import ./x.nix)", "unknown"},
		{"import in an update", "import ./x.nix // { a = 1; }", "unknown"},
		{"import in a set", "{ a = import ./x.nix; }", "set"},
		{"import in a condition", "if import ./x.nix then 1 else 2", "unknown"},
		{"import with a fallback", "(import ./x.nix).a or 1", "unknown"},

		// TestShadowedImport, TestShadowedPkgs, TestShadowedConfig.
		{"shadowed import", "let import = x: x; in import ./x.nix", "unknown"},
		{"import parameter", "import: import ./x.nix", "unknown"},
		{"shadowed callPackage", "let callPackage = f: 1; in callPackage ./x.nix { }", "unknown"},
		{"callPackage of a local set", "let my.callPackage = 1; in my.callPackage ./x.nix { }", "unknown"},
		{"shadowed pkgs", "let pkgs = { a = { }; }; in pkgs", "set"},
		{"shadowed pkgs import", "let pkgs = import ./pkgs.nix; in pkgs.a", "import ./pkgs.nix/0 a"},
		{"unknown pkgs", "let pkgs = f 1; in pkgs", "unknown"},
		{"pkgs in a local with", "with { pkgs = 1; }; pkgs", "unknown"},
		{"pkgs beside a local with", "with { a = 1; }; pkgs", "packages"},
		{"pkgs in an imported with", "with import ./x.nix; pkgs", "unknown"},
		{"shadowed config", "let config = { a = { }; }; in config.a", "set"},

		{"free pkgs", "pkgs.hello", "packages hello"},
		{"pkgs formal", "{ pkgs, ... }: pkgs.hello", "packages hello"},
		{"pkgs parameter", "pkgs: pkgs.hello", "packages hello"},
		{"pkgs alias", "{ pkgs }: let p = pkgs; in p.hello", "packages hello"},
		{"pkgs inherited", "{ pkgs }: let inherit (pkgs) lib; in lib.strings", "packages lib.strings"},
		{"pkgs.pkgs", "pkgs.pkgs.hello", "packages hello"},
		{"nixpkgs path", "(import <nixpkgs> { }).hello", "packages hello"},
		{"nixpkgs input", "{ nixpkgs }: import nixpkgs { }", "packages"},
		{"nixpkgs of inputs", "{ inputs }: import inputs.nixpkgs { }", "packages"},
		{"nixpkgs not applied", "import <nixpkgs>", "import <nixpkgs>/0"},
		{"local nixpkgs", "let nixpkgs = ./n; in import nixpkgs { }", "import nixpkgs/1"},
		{"legacyPackages", "nixpkgs.legacyPackages.x86_64-linux.hello", "packages hello"},
		{"legacyPackages computed", "{ inputs, s }: inputs.nixpkgs.legacyPackages.${s}", "packages"},
		{"legacyPackages without system", "nixpkgs.legacyPackages", "unknown"},
		{"quoted name", `pkgs."hello"`, "packages hello"},
		{"computed name", "pkgs.${x}", "unknown"},

		{"config", "{ config, ... }: config.services", "config services"},
		{"config alias", "{ config }: let cfg = config.services.x; in cfg.y", "config services.x.y"},
		{"at pattern", "{ a }@pkgs: pkgs", "unknown"},

		{"alias cycle", "let a = b; b = a; in a", "unknown"},
		{"self reference", "let a = a.b; in a", "unknown"},
		{"endless function", "let f = x: f x; in f 1", "unknown"},
		{"cyclic inherit", "let inherit (a) a; in a", "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyze(t, tc.src)
			if got := describe(f.Origin(innermost(f))); got != tc.want {
				t.Errorf("%s\n got %s\nwant %s", tc.src, got, tc.want)
			}
		})
	}
}

// describeTarget returns the source with `¦` before the name the target leads to,
// or the import it leads to.
func describeTarget(src string, target Target, ok bool) string {
	switch {
	case !ok:
		return "nothing"
	case target.Import.Kind == OriginImport:
		return describe(target.Import)
	}
	at := target.Range.Start.Character // sources are one ASCII line
	return src[:at] + "¦" + src[at:]
}

func TestResolve(t *testing.T) {
	// want is the source with ¦ before the definition, "nothing", or an import.
	tests := []struct{ name, want string }{
		{"plain", "let c = { a = 1; ¦b = 2; }; in c.b"},
		{"nested", "let c = { a = { ¦b = 2; }; }; in c.a.b"},
		{"function body applied", "let f = x: { ¦a = 1; }; in (f 1).a"},
		{"legacy let", "let { body = c.a; c = { ¦a = 1; }; }"},

		// TestDefinitionDottedRoots.
		{"dotted path", "let c = { ¦a.b = 1; }; in c.a.b"},
		{"dotted root", "let c = { ¦a.b = 1; a.c = 2; }; in c.a"},
		{"second dotted", "let c = { a.b = 1; ¦a.c = 2; }; in c.a.c"},
		{"dotted variable", "let c.a = 1; ¦c.b = 2; in c.b"},
		{"set and dotted", "let c = { a = { b = 1; }; ¦a.c = 2; }; in c.a.c"},
		{"quoted", `let c = { ¦"b" = 2; }; in c.b`},

		// TestDefinitionInheritFromLocal and TestDefinitionAlias.
		{"inherit from", "let c = { ¦a = { b = 1; }; }; in c.a"},
		{"through inherit from", "let c = { a = { ¦b = 1; }; }; d = { inherit (c) a; }; in d.a.b"},
		{"through inherit", "let a = { ¦b = 1; }; d = { inherit a; }; in d.a.b"},
		{"alias", "let c = { ¦a = 1; }; d = c; in d.a"},
		{"rec", "let c = rec { a = b; b = { ¦x = 1; }; }; in c.a.x"},
		{"inner scope wins", "let c = { a = 1; }; in let c = { ¦a = 2; }; in c.a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checkTarget(t, strings.Replace(tc.want, "¦", "", 1), tc.want)
		})
	}

	others := []struct{ name, src, want string }{
		// TestDefinitionUnappliedFunction.
		{"unapplied function", "let f = x: { a = 1; }; in f.a", "nothing"},
		{"missing", "let c = { a = 1; }; in c.b", "nothing"},
		{"parameter", "c: c.a", "nothing"},
		{"update", "let c = { a = 1; } // { b = 2; }; in c.a", "nothing"},
		{"package", "pkgs.hello", "nothing"},
		{"cycle", "let a = b; b = a; in a.c", "nothing"},

		// TestDefinitionImportSelectPrefix: the whole path goes to the file.
		{"import", "(import ./x.nix).a.b", "import ./x.nix/0 a.b"},
		{"import applied", "let l = import ./x.nix { }; in l.a", "import ./x.nix/1 a"},
		{"import below a name", "let l.x = import ./x.nix; in l.x.a.b", "import ./x.nix/0 a.b"},
		{"inherit from import", "let l = { inherit (import ./x.nix) a; }; in l.a.b", "import ./x.nix/0 a.b"},
	}
	for _, tc := range others {
		t.Run(tc.name, func(t *testing.T) { checkTarget(t, tc.src, tc.want) })
	}
}

func checkTarget(t *testing.T, src, want string) {
	t.Helper()
	f := analyze(t, src)
	expr := innermost(f)
	if expr.Kind() == "let_attrset_expression" {
		expr = syntax.Unwrap(bindingByName(f, "body").Value)
	}
	path, ok := syntax.StaticPath(expr.ChildByFieldName("attrpath"))
	if !ok {
		t.Fatalf("%s does not end in a select", src)
	}
	target, ok := f.Resolve(f.Origin(expr.ChildByFieldName("expression")), path)
	if got := describeTarget(src, target, ok); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestResolveTop(t *testing.T) {
	tests := []struct {
		src  string
		args int
		want string
	}{
		{"{ a = 1; ¦b = 2; }", 0, ""},
		{"{ a = 1; b = 2; }", 1, "nothing"},
		{"{ x }: { ¦b = 2; }", 1, ""},
		{"{ x }: { b = 2; }", 0, "nothing"},
		{"x: y: { ¦b = 2; }", 2, ""},
		{"let b = 1; in { inherit ¦b; }", 0, ""},
		{"import ./x.nix", 1, "import ./x.nix/1 b"},
		{"", 0, "nothing"},
	}
	for _, tc := range tests {
		src := strings.Replace(tc.src, "¦", "", 1)
		want := tc.want
		if want == "" {
			want = tc.src
		}
		target, ok := analyze(t, src).ResolveTop([]string{"b"}, tc.args)
		if got := describeTarget(src, target, ok); got != want {
			t.Errorf("%d arguments\n got %s\nwant %s", tc.args, got, want)
		}
	}
}

// TestWithOriginsInnermostFirst includes a `with` whose own environment sits in
// another one.
func TestWithOriginsInnermostFirst(t *testing.T) {
	f := analyze(t, "{ pkgs, lib }: with lib; with { a = 1; }; with pkgs.gnome; [ x ]")
	var got []string
	for _, o := range f.WithOrigins(f.References[len(f.References)-1]) {
		got = append(got, describe(o))
	}
	if want := []string{"packages gnome", "set", "unknown"}; !slices.Equal(got, want) {
		t.Errorf("WithOrigins = %v, want %v", got, want)
	}
}
