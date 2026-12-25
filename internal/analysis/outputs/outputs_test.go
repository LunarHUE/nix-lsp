package outputs

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t testing.TB, source string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return tree, scopes.Analyze(tree)
}

// split turns "packages.*.a" into a path, with * for AnySystem.
func split(path string) []string {
	names := strings.Split(path, ".")
	for i, name := range names {
		if name == "*" {
			names[i] = AnySystem
		}
	}
	return names
}

// show renders definitions as "line:text", then "-> file(args) rest".
func show(source string, tree *syntax.Tree, defs []Definition) string {
	var all []string
	for _, d := range defs {
		text := source[tree.OffsetAt(d.Range.Start):tree.OffsetAt(d.Range.End)]
		s := fmt.Sprintf("%d:%s", d.Range.Start.Line+1, text)
		if d.File != nil {
			s += " -> " + d.File.Literal
			if d.File.Args > 0 {
				s += fmt.Sprintf("(%d)", d.File.Args)
			}
		}
		if len(d.Rest) > 0 {
			s += " " + strings.Join(d.Rest, ".")
		}
		all = append(all, s)
	}
	return strings.Join(all, ", ")
}

// flakeOf wraps the outputs value in a flake.nix, on line 1.
func flakeOf(outputs string) string {
	return "{ outputs = { self, nixpkgs, flake-utils, flake-parts, ... }@inputs: " + outputs + "; }"
}

func TestFind(t *testing.T) {
	const each = "let forAllSystems = nixpkgs.lib.genAttrs [ \"x86_64-linux\" \"aarch64-linux\" ]; in "
	for _, tc := range []struct{ name, source, path, want string }{
		{"nested", flakeOf("{ nixosModules = {\nfoo = 1; }; }"), "nixosModules.foo", "2:foo"},
		{"dotted", flakeOf("{\nnixosModules.foo = 1; }"), "nixosModules.foo", "2:foo"},
		{"prefix", flakeOf("{\nnixosModules.foo = 1; }"), "nixosModules", "2:nixosModules"},
		{"quoted", flakeOf("{\nnixosModules.\"foo\" = 1; }"), "nixosModules.foo", `2:"foo"`},
		{"spread", flakeOf("{ a.x = 1;\na.y = 2; }"), "a.y", "2:y"},
		{"missing", flakeOf("{ a.x = 1; }"), "a.y", ""},
		{"inside a value", flakeOf("{ a = 1; }"), "a.y", ""},
		{"path", flakeOf("{ nixosModules.foo = ./foo.nix; }"), "nixosModules.foo", "1:foo -> ./foo.nix"},
		{"import", flakeOf("{ nixosModules.foo = import ./foo.nix; }"), "nixosModules.foo", "1:foo -> ./foo.nix"},
		{"import with arguments", flakeOf("{ nixosModules.foo = (import ./foo.nix) inputs { }; }"), "nixosModules.foo", "1:foo -> ./foo.nix(2)"},
		{"import to continue in", flakeOf("{ nixosModules = import ./m { a = 1; }; }"), "nixosModules.foo", "1:nixosModules -> ./m(1) foo"},
		{"import of everything", flakeOf("import ./outputs.nix inputs"), "a.b", "1:./outputs.nix -> ./outputs.nix(1) a.b"},
		{"outputs is an import", "{ outputs = import ./o.nix; }", "a", "1:./o.nix -> ./o.nix(1) a"},
		{"attribute of an import", flakeOf("{ a = (import ./x.nix).b; }"), "a.c", "1:a -> ./x.nix b.c"},
		{"interpolated path", flakeOf("{ a = ./${nixpkgs}/x.nix; }"), "a", "1:a"},
		{"wrappers", flakeOf("(let x = 1; in with nixpkgs; assert true; rec {\na = 1; })"), "a", "2:a"},
		{"local name", flakeOf("let\nms = {\nfoo = ./foo.nix; }; in { nixosModules = ms; }"), "nixosModules.foo", "3:foo -> ./foo.nix"},
		{"local value", flakeOf("let f = import ./foo.nix; in {\na = f; }"), "a", "2:a -> ./foo.nix"},
		{"local dotted", flakeOf("let ms.a = 1;\nms.b = 2; in { m = ms; }"), "m.b", "2:b"},
		{"rec name", flakeOf("rec {\na = { x = 1; };\nb = a; }"), "b.x", "2:x"},
		{"inherit", flakeOf("let foo = ./foo.nix; in { nixosModules = {\ninherit foo; }; }"), "nixosModules.foo", "2:foo -> ./foo.nix"},
		{"inherit from", flakeOf("let m = { foo = ./foo.nix; }; in {\ninherit (m) foo; }"), "foo", "2:foo -> ./foo.nix"},
		{"inherit from an import", flakeOf("{\ninherit (import ./m.nix) foo; }"), "foo.x", "2:foo -> ./m.nix foo.x"},
		{"update right", flakeOf("{ a = 1; } // {\na = 2; }"), "a", "2:a"},
		{"update left", flakeOf("{\na = 1; } // { b = 2; }"), "a", "2:a"},
		{"update is shallow", flakeOf("{ a.x = 1; } // { a.y = 2; }"), "a.x", ""},
		{"update with unknown", flakeOf("{ a = 1; } // nixpkgs.lib.foo"), "a", ""},
		{"update of unknown", flakeOf("nixpkgs.lib.foo // {\na = 1; }"), "a", "2:a"},
		{"update with import", flakeOf("{ a = 1; } // import ./b.nix"), "a", ""},
		{"recursiveUpdate", flakeOf("nixpkgs.lib.recursiveUpdate {\na.x = 1; } { a.y = 2; }"), "a.x", "2:x"},
		{"recursiveUpdate right", flakeOf("nixpkgs.lib.recursiveUpdate { a.x = 1; } {\na.x = 2; }"), "a.x", "2:x"},
		{"conditional", flakeOf("if nixpkgs ? a then { a = 1; } else { a = 2; }"), "a", ""},
		{"computed set", flakeOf("builtins.mapAttrs (n: v: v) {\na = 1; }"), "a", "2:a"},
		{"computed name beside", flakeOf("{ ${nixpkgs.x} = 1;\na = 1; }"), "a", "2:a"},
		{"computed name hides", flakeOf("{ a = 1; } // { ${nixpkgs.x} = 1; }"), "a", ""},
		{"computed name", flakeOf("{ m.${nixpkgs.x} = 1; }"), "m.a", ""},
		{"known computed name", flakeOf("let host = \"a\"; in {\nm.${host} = 1; }"), "m.a", "2:${host}"},
		{"loop", flakeOf("let a = b; b = a; in a"), "a", ""},
		{"recursion", flakeOf("let f = x: f x; in f 1"), "a", ""},
		{"no outputs", "{ inputs = { }; }", "a", ""},
		{"not a flake", "{ pkgs }: { outputs = { a = 1; }; }", "a", ""},
		{"shadowed let", flakeOf("let m = { a = 1; }; in let m = {\na = 2; }; in m"), "a", "2:a"},

		{"static system", flakeOf("{ packages.x86_64-linux.hello = 1; }"), "packages.x86_64-linux.hello", "1:hello"},
		{"any system", flakeOf("{ packages.x86_64-linux.a = 1;\npackages.aarch64-darwin.a = 1; }"), "packages.*.a", "1:a, 2:a"},
		{"other system", flakeOf("{ packages.x86_64-linux.hello = 1; }"), "packages.aarch64-linux.hello", ""},
		{"computed system", flakeOf("let system = \"x86_64-linux\"; in {\npackages.${system}.hello = 1; }"), "packages.x86_64-linux.hello", "2:hello"},
		{"computed other system", flakeOf("let system = \"x86_64-linux\"; in { packages.${system}.a = 1; }"), "packages.aarch64-linux.a", ""},
		{"computed system set", flakeOf("let system = \"x86_64-linux\"; in { packages.${system} = {\nhello = 1; }; }"), "packages.*.hello", "2:hello"},
		{"system is not a wildcard elsewhere", flakeOf("{ m.${nixpkgs.system}.a = 1; }"), "m.foo.a", ""},
		{"genAttrs", flakeOf("{ packages = nixpkgs.lib.genAttrs systems (system: {\nhello = 1; }); }"), "packages.x86_64-linux.hello", "2:hello"},
		{"genAttrs without the system", flakeOf("{ packages = nixpkgs.lib.genAttrs [ \"x86_64-linux\" ] (system: { a = 1; }); }"), "packages.aarch64-linux.a", ""},
		{"genAttrs of hosts", flakeOf("{ m = nixpkgs.lib.genAttrs [ \"a\" ] (n: { x = 1; }); }"), "m.a.x", "1:x"},
		{"genAttrs of other hosts", flakeOf("{ m = nixpkgs.lib.genAttrs hosts (n: { x = 1; }); }"), "m.a.x", ""},
		{"forAllSystems applied", flakeOf(each + "{ packages = forAllSystems (system: {\nhello = 1; }); }"), "packages.*.hello", "2:hello"},
		{"forAllSystems with a function", flakeOf("let forAll = f: nixpkgs.lib.genAttrs [ \"x86_64-linux\" ] (system: f { pkgs = 1; }); in { packages = forAll ({ pkgs }: {\nhello = import ./h.nix; }); }"), "packages.*.hello", "2:hello -> ./h.nix"},
		{"unknown forAllSystems", flakeOf("{ packages = nixpkgs.lib.forAllSystems (system: { a = 1; }); }"), "packages.*.a", ""},
		{"argument set", flakeOf("let f = { m, n ? { b = 2; } }: { x = m; y = n; }; in f { m = {\na = 1; }; }"), "x.a", "2:a"},
		{"argument default", flakeOf("let f = { m, n ? {\nb = 2; } }: { x = m; y = n; }; in f { m = 1; }"), "y.b", "2:b"},
		{"local function", flakeOf("let f = x: {\na = x; }; in { m = f ./a.nix; }"), "m.a", "2:a -> ./a.nix"},
		{"formatter", flakeOf(each + "{\nformatter = forAllSystems (s: nixpkgs.x); }"), "formatter.*", "2:formatter"},
		{"eachDefaultSystem", flakeOf("flake-utils.lib.eachDefaultSystem (system: let p = 1; in {\npackages.hello = p; })"), "packages.*.hello", "2:hello"},
		{"eachDefaultSystem needs a system", flakeOf("flake-utils.lib.eachDefaultSystem (system: { packages.hello = 1; })"), "packages.hello", ""},
		{"eachSystem", flakeOf("flake-utils.lib.eachSystem [ \"x86_64-linux\" ] (system: { packages.a = 1; })"), "packages.aarch64-linux.a", ""},
		{"eachDefaultSystem and more", flakeOf("flake-utils.lib.eachDefaultSystem (system: { packages.a = 1; }) // {\noverlays.default = 1; }"), "overlays.default", "2:default"},
		{"pipe", flakeOf("(system: {\npackages.a = 1; }) |> flake-utils.lib.eachDefaultSystem"), "packages.*.a", "2:a"},

		{"flake-parts flake", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { flake = {\noverlays.default = 1; }; }"), "overlays.default", "2:default"},
		{"flake-parts dotted", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } ({ withSystem, ... }: {\nflake.a.b = 1; })"), "a.b", "2:b"},
		{"flake-parts perSystem", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { perSystem = { pkgs, ... }: {\npackages.hello = 1; }; }"), "packages.*.hello", "2:hello"},
		{"flake-parts config", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { config.perSystem = _: { config = {\npackages.a = 1; }; }; }"), "packages.x86_64-linux.a", "2:a"},
		{"flake-parts perSystem option", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { perSystem = _: { treefmt.a = 1; }; }"), "treefmt.*.a", ""},
		{"flake-parts both", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { flake.packages.x86_64-linux.b = 1; perSystem = _: {\npackages.a = 1; }; }"), "packages.*.a", "2:a"},
		{"flake-parts inline module", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { imports = [ {\nflake.a = 1; } ]; }"), "a", "2:a"},
		{"flake-parts is not a set", flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { flake.a = 1; }"), "flake.a", ""},
		{"another mkFlake", flakeOf("utils.lib.mkFlake { a = 1; }"), "a", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, file := parse(t, tc.source)
			if got := show(tc.source, tree, Of(tree, file).Find(split(tc.path))); got != tc.want {
				t.Errorf("Find(%s) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestDefinitionValue(t *testing.T) {
	source := flakeOf("let foo = f { }; bar = foo; in { a.x = 1; b = (2); inherit bar; }")
	tree, file := parse(t, source)
	for path, want := range map[string]string{"a.x": "1", "b": "2", "bar": "f { }", "a": ""} {
		defs := Of(tree, file).Find(split(path))
		if len(defs) != 1 || defs[0].Value.Text() != want {
			t.Errorf("%s: %+v, want the value %q", path, defs, want)
		}
	}
}

func TestModules(t *testing.T) {
	for _, tc := range []struct{ outputs, want string }{
		{"flake-parts.lib.mkFlake { inherit inputs; } { imports = [ ./a.nix inputs.x.flakeModule (import ./b.nix { }) ./c ]; }", "./a.nix 0, ./b.nix 1, ./c 0"},
		{"flake-parts.lib.mkFlake { inherit inputs; } { imports = [ ./a.nix ] ++ [ ./b.nix ] ++ more; }", "./a.nix 0, ./b.nix 0"},
		{"flake-parts.lib.mkFlake { inherit inputs; } { imports = [ { imports = [ ./a.nix ]; } ]; }", "./a.nix 0"},
		{"flake-parts.lib.mkFlake { inherit inputs; } ./parts", "./parts 0"},
		{"{ imports = [ ./a.nix ]; }", ""},
	} {
		tree, file := parse(t, flakeOf(tc.outputs))
		var got []string
		for _, f := range Of(tree, file).Modules() {
			got = append(got, fmt.Sprint(f.Literal, " ", f.Args))
		}
		if strings.Join(got, ", ") != tc.want {
			t.Errorf("%s: %q, want %q", tc.outputs, got, tc.want)
		}
	}
}

func TestOtherFiles(t *testing.T) {
	source := "{ pkgs, ... }: {\nfoo = 1; ${pkgs.system}.bar = 2; }"
	tree, file := parse(t, source)
	for _, tc := range []struct {
		args       int
		path, want string
	}{{1, "foo", "2:foo"}, {0, "foo", ""}, {2, "foo", ""}, {1, "x86_64-linux.bar", "2:bar"}} {
		if got := show(source, tree, OfImport(tree, file, tc.args).Find(split(tc.path))); got != tc.want {
			t.Errorf("%d arguments, %s: %q, want %q", tc.args, tc.path, got, tc.want)
		}
	}

	source = "{ self, ... }: { imports = [ ./b.nix ];\nflake.a = 1; perSystem = _: {\ndevShells.default = 1; }; }"
	tree, file = parse(t, source)
	module := OfModule(tree, file, 0)
	for path, want := range map[string]string{"a": "2:a", "devShells.*.default": "3:default", "flake": ""} {
		if got := show(source, tree, module.Find(split(path))); got != want {
			t.Errorf("module %s: %q, want %q", path, got, want)
		}
	}
	if got := module.Modules(); len(got) != 1 || got[0].Literal != "./b.nix" {
		t.Errorf("module imports %v", got)
	}
}

// opener opens the given files by path, and the default.nix in a directory.
func opener(t *testing.T, files map[string]string) Open {
	return func(path string) (string, *syntax.Tree, *scopes.File) {
		path = filepath.ToSlash(path)
		if _, ok := files[path]; !ok {
			path += "/default.nix"
		}
		source, ok := files[path]
		if !ok {
			return "", nil, nil
		}
		tree, file := parse(t, source)
		return path, tree, file
	}
}

func TestLocate(t *testing.T) {
	files := map[string]string{
		"/w/flake.nix":         flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { imports = [ ./parts ./gone.nix ]; flake.lib = import ./lib.nix nixpkgs; flake.m = ./m.nix; }"),
		"/w/parts/default.nix": "{ imports = [ ../flake-module.nix ./default.nix ];\nflake.overlays.a = 1; }",
		"/w/flake-module.nix":  "{\nflake.overlays.b = 1; }",
		"/w/lib.nix":           "lib: {\ninherit (import ./more.nix) deep; inherit (import ./gone.nix) lost; }",
		"/w/more.nix":          "{ deep = {\nf = 1; }; }",
	}
	open := opener(t, files)
	for path, want := range map[string]string{
		"overlays.a": "/w/parts/default.nix:2",
		"overlays.b": "/w/flake-module.nix:2",
		"lib.deep.f": "/w/more.nix:2",
		"lib.deep":   "/w/lib.nix:2",
		"lib.lost":   "/w/lib.nix:2",
		"lib.lost.f": "",
		"lib.none":   "",
		"m":          "/w/flake.nix:1 /w/m.nix",
		"nothing":    "",
	} {
		var got []string
		for _, at := range Locate("/w/flake.nix", split(path), open) {
			got = append(got, strings.TrimSpace(fmt.Sprintf("%s:%d %s", at.Path, at.Range.Start.Line+1, filepath.ToSlash(at.Target))))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestNames(t *testing.T) {
	files := map[string]string{
		"/w/flake.nix":   flakeOf("{ nixosModules = { a = 1; b.c = 2; }; lib = import ./lib.nix 1; packages.x86_64-linux.p = 1; checks = nixpkgs.lib.genAttrs [ \"x86_64-linux\" other ] (s: { t = 1; }); } // { more.x = 1; }"),
		"/w/lib.nix":     "x: { f = 1; deep.g = 2; }",
		"/m/flake.nix":   flakeOf("flake-parts.lib.mkFlake { inherit inputs; } { imports = [ ./parts.nix ]; flake.overlays.a = 1; perSystem = { pkgs, ... }: { packages.p = 1; }; }"),
		"/m/parts.nix":   "{ flake = { overlays.b = 1; lib = { }; }; perSystem.packages.q = 1; }",
		"/e/flake.nix":   flakeOf("flake-utils.lib.eachDefaultSystem (system: { packages = rec { a = 1; b = 2; }; })"),
		"/bad/flake.nix": "{ outputs = { self }: { a = 1; b = self. ; }; }",
	}
	for question, want := range map[string]string{
		"/w ":                      "checks lib more nixosModules packages",
		"/w nixosModules":          "a b",
		"/w nixosModules.b":        "c",
		"/w lib":                   "deep f",
		"/w lib.deep":              "g",
		"/w packages":              "x86_64-linux",
		"/w packages.*":            "p",
		"/w checks":                "x86_64-linux",
		"/w checks.x86_64-linux":   "t",
		"/w nothing":               "",
		"/w nixosModules.a":        "",
		"/m ":                      "lib overlays packages",
		"/m overlays":              "a b",
		"/m packages.x86_64-linux": "p q",
		"/e ":                      "packages",
		"/e packages":              "",
		"/e packages.*":            "a b",
		"/bad ":                    "a b",
		"/gone ":                   "",
	} {
		dir, path, _ := strings.Cut(question, " ")
		var names []string
		if path != "" {
			names = split(path)
		}
		if got := strings.Join(Names(dir+"/flake.nix", names, opener(t, files)), " "); got != want {
			t.Errorf("%s: %q, want %q", question, got, want)
		}
	}
}

func TestBrokenSource(t *testing.T) {
	source := flakeOf("let f = x: { packages.${x}.a = f x // { b = import ./x; }; }; in flake-utils.lib.eachDefaultSystem (s: f s) // { inherit (self.a) c; }")
	for i := range source {
		for _, broken := range []string{source[:i], source[:i] + source[i+1:]} {
			tree, file := parse(t, broken)
			Of(tree, file).Find(split("packages.*.a"))
			OfModule(tree, file, 1).Modules()
			References(tree, file)
			ReferenceAt(tree, file, tree.PositionAt(i))
		}
	}
	Of(nil, nil).Find([]string{"a"})
	References(nil, nil)
}
