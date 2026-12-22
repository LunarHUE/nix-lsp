package signature

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t testing.TB, src string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree, scopes.Analyze(tree)
}

// testSources serves files from a map, and one function of lib and pkgs.
func testSources(t testing.TB, files map[string]string) Sources {
	return Sources{
		Load: func(_ *scopes.File, path syntax.Node) *scopes.File {
			src, ok := files[path.Text()]
			if !ok {
				return nil
			}
			_, file := parse(t, src)
			return file
		},
		Lib: func(path []string) *Function {
			if strings.Join(path, ".") != "strings.join" && strings.Join(path, ".") != "join" {
				return nil
			}
			return &Function{Params: []Param{{Name: "sep"}, {Name: "list"}}}
		},
		Package: func(path []string) *Function {
			if strings.Join(path, ".") != "stdenv.mkDerivation" {
				return nil
			}
			return &Function{Params: []Param{{Name: "attrs", Pattern: true, Open: true, Fixpoint: true, Formals: []Formal{{Name: "pname"}, {Name: "src"}}}}}
		},
	}
}

// describeHelp writes the label with the current part in angle brackets.
func describeHelp(h Help) string {
	l := h.Label()
	part := l.Parts[l.Active]
	return l.Text[:part[0]] + "<" + l.Text[part[0]:part[1]] + ">" + l.Text[part[1]:]
}

func helpAt(t testing.TB, src string, offset int, sources Sources) string {
	t.Helper()
	tree, file := parse(t, src)
	h, ok := At(context.Background(), tree, file, offset, sources)
	if !ok {
		return ""
	}
	return describeHelp(h)
}

func TestAt(t *testing.T) {
	files := map[string]string{
		"./f.nix":     "{ a, b ? 1, ... }: a",
		"./curry.nix": "x: { a }: y: x",
		"./set.nix":   "{ inner = { g = p: q: p; }; }",
		"./hop.nix":   "import ./f.nix",
		"./loop.nix":  "import ./loop.nix",
		"./pkg.nix":   "{ stdenv, extra ? null }: stdenv.mkDerivation { }",
	}
	tests := []struct{ src, want string }{
		// The same file.
		{"let f = a: b: a; in f ¦", "f <a> b"},
		{"let f = a: b: a; in f 1¦", "f <a> b"},
		{"let f = a: b: a; in f 1 ¦", "f a <b>"},
		{"let f = a: b: a; in f 1 2 ¦", ""},
		{"let f = a: b: a; in f¦", ""},
		{"let f = { a, b ? 1, ... }: a; in f { ¦ }", "f <{ a, b ? 1, ... }>"},
		{"let f = { a, b ? 1, ... }: a; in f { a = ¦; }", "f { <a>, b ? 1, ... }"},
		{"let f = { a, b ? 1, ... }: a; in f { a = 1; b = 2¦; }", "f { a, <b ? 1>, ... }"},
		{"let f = { a, b ? 1, ... }: a; in f { z = ¦; }", "f <{ a, b ? 1, ... }>"},
		{"let f = { a }: b: a; in f { a = 1; } ¦", "f { a } <b>"},
		{"let f = { a }: { a }: a; in f { a = 1; } { a = ¦; }", "f { a } { <a> }"},
		{"let f = args@{ a }: a; in f { a = ¦; }", "f { <a> }"},
		{"let f = x: let y = x; in z: y; in f 1 ¦", "f x <z>"},
		{"let f = { }: 1; in f {¦}", "f <{ }>"},
		{"let s = { f = a: a; }; in s.f ¦", "s.f <a>"},
		{"rec { f = a: a; b = f ¦; }", "f <a>"},
		{"(a: b: a) ¦", "(a: b: a) <a> b"},
		{"(a: b: a) 1 ¦", "(a: b: a) a <b>"},
		{"let f = a: a; in [ (f ¦) ]", "f <a>"},
		{"let f = a: a; in [ f ¦ ]", ""},
		{"let f = a: a; in 1 |> f¦", ""},
		{"let f = a: { b }: a; g = f 1; in g { b = ¦; }", "g { <b> }"},
		// A set or lambda whose attributes the function does not name is about
		// something else, such as the options in `lib.mkIf cond { ... }`.
		{"let f = { a }: a; in f (x: { a = ¦; })", ""},
		{"let f = c: x: x; in f 1 { a = ¦; }", ""},
		{"let f = c: x: x; in f 1 {¦}", ""},
		{"let f = x: x; in f [ { a = ¦; } ]", ""},
		{"let f = x: x; in f { a = [ (f ¦) ]; }", "f <x>"},
		{"let f = { a }: a; g = x: x; in f { a = g { b = ¦; }; }", "f { <a> }"},
		{"let f = { a }: a; in f { a = { b = { c = ¦; }; }; }", "f { <a> }"},
		// The inner call is unknown, so the outer one shows.
		{"let f = a: a; in f (q ¦)", "f <a>"},
		{"let f = a: a; g = b: b; in f (g ¦)", "g <b>"},
		// Unknown and shadowed functions.
		{"f: f ¦", ""},
		{"q ¦", ""},
		{"let f = if x then a: a else b: b; in f ¦", ""},

		// Other files.
		{"import ./f.nix { a = ¦; }", "import ./f.nix { <a>, b ? 1, ... }"},
		{"import ./f.nix { ¦ }", "import ./f.nix <{ a, b ? 1, ... }>"},
		{"(import ./f.nix) { b = ¦; }", "(import ./f.nix) { a, <b ? 1>, ... }"},
		{"import ./hop.nix { a = ¦; }", "import ./hop.nix { <a>, b ? 1, ... }"},
		{"import ./loop.nix { a = ¦; }", ""},
		{"import ./gone.nix { a = ¦; }", ""},
		{"import ./curry.nix 1 { a = 1; } ¦", "import ./curry.nix x { a } <y>"},
		{"(import ./set.nix).inner.g 1 ¦", "(import ./set.nix).inner.g p <q>"},
		{"let s = import ./set.nix; in s.inner.g ¦", "s.inner.g <p> q"},
		{"{ pkgs }: pkgs.callPackage ./pkg.nix { extra = ¦; }", "pkgs.callPackage ./pkg.nix { stdenv, <extra ? null> }"},
		{"{ callPackage }: callPackage ./pkg.nix {¦}", "callPackage ./pkg.nix <{ stdenv, extra ? null }>"},
		{"{ callPackage }: callPackage ¦", "callPackage <path>"},
		{"{ pkgs }: pkgs.callPackage ./pkg.nix { } ¦", ""},

		// Builtins.
		{"map ¦", "map <f> list"},
		{"builtins.foldl' (a: b: a) ¦", "builtins.foldl' op <nul> list"},
		{"let map = 1; in map ¦", ""},
		{"let builtins = { }; in builtins.foldl' ¦", ""},
		{"builtins.currentSystem ¦", ""},
		{"import ¦", "import <path>"},

		// lib and packages.
		{"{ lib }: lib.join ¦", "lib.join <sep> list"},
		{"{ pkgs }: pkgs.lib.strings.join 1 ¦", "pkgs.lib.strings.join sep <list>"},
		{"{ lib }: with lib; join ¦", "join <sep> list"},
		{"{ lib }: let inherit (lib) join; in join 1 ¦", "join sep <list>"},
		{"{ lib }: lib.nothing ¦", ""},
		{"let lib = { }; in lib.join ¦", ""},
		{"lib.join ¦", ""},
		{"{ lib }: lib.join ¦", "lib.join <sep> list"},
		{"{ stdenv }: stdenv.mkDerivation { src = ¦; }", "stdenv.mkDerivation { pname, <src>, ... }"},
		{"{ stdenv }: stdenv.mkDerivation (self: { src = ¦; })", "stdenv.mkDerivation { pname, <src>, ... }"},
		{"{ pkgs }: with pkgs; stdenv.mkDerivation { src = ¦; }", "stdenv.mkDerivation { pname, <src>, ... }"},

		// Half-typed code. Nothing here parses as written.
		{"let f = { a, b }: a; in {\n  x = f { a = 1; b¦\n  y = 2;\n}", "f { a, <b> }"},
		{"let f = { a, b }: a; in {\n  x = f { a = ¦\n  y = 2;\n}", "f { <a>, b }"},
		{"let f = a: b: a; in {\n  x = f 1 ¦\n  y = 2;\n}", "f a <b>"},
		{"let f = a: b: a; in {\n  x = f 1 (¦\n  y = 2;\n}", "f a <b>"},
		{"let f = a: b: a; in {\n  x = f 1 y.¦\n  y = 2;\n}", "f a <b>"},
		{"let f = a: b: a; in {\n  x = f ./¦\n  y = 2;\n}", "f <a> b"},
		{"{\n  x = let f = a: b: a; z = f ¦\n  y = 2;\n}", "f <a> b"},
		{"let\n  x = f 1 ¦\n  f = a: b: a;\nin x", "f a <b>"},
		{"let f = a: b: a; in if f ¦", "f <a> b"},
		{"let f = a: b: a; in with f ¦", "f <a> b"},
		{"let f = a: b: a; in (if true then f 1 ¦)", "f a <b>"},
		{"let f = a: b: a; in \"${f ¦\"", "f <a> b"},
		// The error is somewhere else.
		{"let f = a: b: a; in { x = f ¦; y = = 2; }", "f <a> b"},
		{"let f = a: b: a; in { y = 1 z = f 1 ¦; }", "f a <b>"},
	}
	for _, tc := range tests {
		src, offset := at(t, tc.src)
		if got := helpAt(t, string(src), offset, testSources(t, files)); got != tc.want {
			t.Errorf("%s\n got %s\nwant %s", tc.src, got, tc.want)
		}
	}
}

func TestFunctionDocs(t *testing.T) {
	src := `{
  other = 1; # not about f

  # unrelated

  /**
    Adds things.

    # Inputs

    ` + "`first`" + `

    : The first one,
      on two lines.

    ` + "`c`" + ` (Int)
    : From the list.

    # Type

    ` + "```" + `
    f :: Int -> Int
    ` + "```" + `
  */
  f = first: {
    # Above a,
    # twice.
    a,
    b ? 1, # beside b

    # a section

    c,
    /* inline */ d, e ? [ /* no */ ],
    last # beside last
  }: first;
}`
	tree, _ := parse(t, src)
	var f *Function
	tree.Walk(func(n syntax.Node) bool {
		if f == nil && n.Kind() == "function_expression" {
			f = FromNode(n)
		}
		return f == nil
	})
	got := fmt.Sprintf("type %q summary %q first %q", f.Type, Summary(f.Doc), f.Params[0].Doc)
	for _, formal := range f.Params[1].Formals {
		got += fmt.Sprintf("\n%s ? %q %q", formal.Name, formal.Default, formal.Doc)
	}
	want := `type "f :: Int -> Int" summary "Adds things." first "The first one,\non two lines."
a ? "" "Above a,\ntwice."
b ? "1" "beside b"
c ? "" "From the list."
d ? "" "inline"
e ? "[ /* no */ ]" ""
last ? "" "beside last"`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestFunctionDocPlaces(t *testing.T) {
	tests := []struct{ src, want string }{
		{"# doc\nx: x", "doc"},
		{"# doc\n\nx: x", ""},
		{"{\n  # doc\n  # more\n  f = x: x; }", "doc\nmore"},
		{"{\n  a = 1; # a\n  f = x: x; }", ""},
		{"{ f = /** doc */ x: x; }", "doc"},
		{"let\n  # doc\n  f = (x: x); in f", "doc"},
		{"{\n  # doc\n  f = g (x: x); }", ""},
	}
	for _, tc := range tests {
		tree, _ := parse(t, tc.src)
		got := "no function"
		tree.Walk(func(n syntax.Node) bool {
			if n.Kind() == "function_expression" {
				got = FromNode(n).Doc
				return false
			}
			return true
		})
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestMissing(t *testing.T) {
	p := Param{Formals: []Formal{{Name: "a", Optional: true}, {Name: "b"}, {Name: "c"}, {Name: "d", Optional: true}}}
	var names []string
	for _, f := range p.Missing([]string{"c", "x"}) {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, " "); got != "b a d" {
		t.Errorf("got %q, want %q", got, "b a d")
	}
}

// TestPartialLabel checks that a long list of optional attributes stays out of the
// label, except for the current one.
func TestPartialLabel(t *testing.T) {
	p := Param{Pattern: true, Open: true, Partial: true, Formals: []Formal{{Name: "a"}, {Name: "b", Optional: true}, {Name: "c", Optional: true}}}
	for formal, want := range map[int]string{-1: "f <{ a, ... }>", 0: "f { <a>, ... }", 1: "f { a, <b>, ... }", 2: "f { a, <c>, ... }"} {
		if got := describeHelp(Help{Function: &Function{Name: "f", Params: []Param{p}}, Formal: formal}); got != want {
			t.Errorf("formal %d: got %s, want %s", formal, got, want)
		}
	}
}

// TestLabelUnits checks that offsets count UTF-16 units, as LSP does.
func TestLabelUnits(t *testing.T) {
	h := Help{Function: &Function{Name: "f", Params: []Param{{Pattern: true, Formals: []Formal{{Name: "a", Default: `"é😀"`}, {Name: "b"}}}}}, Formal: 1}
	l := h.Label()
	if got, want := l.Parts[1], [2]int{15, 16}; got != want {
		t.Errorf("got %v in %q, want %v", got, l.Text, want)
	}
}

// A comment in a code block starts like a heading.
func TestSectionsSkipCode(t *testing.T) {
	const block = "```nix\nf 1\n# a comment\n=> 2\n```"
	doc := "Adds.\n\n" + block + "\n\n# Type\n\n" + block + "\n\n# Examples\n\nMore."
	if got, want := Summary(doc), "Adds.\n\n"+block; got != want {
		t.Errorf("summary %q, want %q", got, want)
	}
	if got := section(doc, "Type"); got != block {
		t.Errorf("section %q, want %q", got, block)
	}
	if got, want := WithoutSection(doc, "Type"), "Adds.\n\n"+block+"\n\n# Examples\n\nMore."; got != want {
		t.Errorf("without the section %q, want %q", got, want)
	}
	list := "1.  ```nix\n    f 1\n    ```"
	if got := section(list+"\n\n# Type\n\na", "Type"); got != "a" {
		t.Errorf("section %q after a code block in a list, want a", got)
	}
	if got := section("```\n# Type\n```", "Type"); got != "" {
		t.Errorf("section %q found in code", got)
	}
}
