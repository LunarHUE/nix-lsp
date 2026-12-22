package fixes

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

func parse(t testing.TB, src string) (*scopes.File, *syntax.Tree) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return scopes.Analyze(tree), tree
}

// problems counts the diagnostics of src by code and message.
func problems(t testing.TB, src string) map[string]int {
	t.Helper()
	file, tree := parse(t, src)
	count := map[string]int{"syntax": tree.ErrorCount()}
	for _, d := range static.BindingDiagnostics(file, tree) {
		count[d.Code+" "+d.Message]++
	}
	return count
}

// apply returns src with fix applied. It fails when the result has a problem src
// had not, or still has all the problems of the fixed kind.
func apply(t testing.TB, src string, fix Fix) string {
	t.Helper()
	out, ok := edit.Apply([]byte(src), fix.Edits)
	if !ok {
		t.Fatalf("%s: bad edits %v", fix.Title, fix.Edits)
	}
	before, after := problems(t, src), problems(t, string(out))
	total := func(m map[string]int) (n int) {
		for key, count := range m {
			if fix.Code != "" && strings.HasPrefix(key, fix.Code+" ") {
				n += count
			}
		}
		return n
	}
	for key, n := range after {
		if n > before[key] {
			t.Errorf("%s: new problem %q in\n%s", fix.Title, key, out)
		}
	}
	if fix.Code != "" && total(after) >= total(before) {
		t.Errorf("%s: %s is still there in\n%s", fix.Title, fix.Code, out)
	}
	return string(out)
}

// cursor cuts the | out of src and returns the empty range there.
func cursor(t testing.TB, src string) (string, syntax.Range) {
	t.Helper()
	before, after, ok := strings.Cut(src, "|")
	if !ok {
		t.Fatalf("no cursor in %q", src)
	}
	_, tree := parse(t, before+after)
	pos := tree.PositionAt(len(before))
	return before + after, syntax.Range{Start: pos, End: pos}
}

func whole(tree *syntax.Tree) syntax.Range {
	return tree.Root().Range()
}

func titles(fixes []Fix) []string {
	var out []string
	for _, f := range fixes {
		out = append(out, f.Title)
	}
	return out
}

func TestUnused(t *testing.T) {
	for _, tt := range []struct{ name, src, title, want string }{
		{"own line", "let\n  |a = 1;\n  b = 2;\nin b\n", "Remove unused 'a'", "let\n  b = 2;\nin b\n"},
		{"one line", "let |a = 1; b = 2; in b", "Remove unused 'a'", "let b = 2; in b"},
		{"one line, last", "let b = 2; |a = 1; in b", "Remove unused 'a'", "let b = 2; in b"},
		{"dotted", "let |a.b = 1; c = 2; in c", "Remove unused 'a'", "let c = 2; in c"},
		{"whole let", "let\n  |a = 1;\nin\n{ b = 2; }\n", "Remove unused 'a'", "{ b = 2; }\n"},
		{"whole let after a colon", "{ x }:let |a = 1; in x", "Remove unused 'a'", "{ x }:x"},
		{"let kept for its comment", "let\n  |a = 1;\n\n  # keep\nin 1\n", "Remove unused 'a'", "let\n  # keep\nin 1\n"},
		{"comments above and beside", "let\n  # about b\n  b = 2; # b\n  # about a\n  # more\n  |a = 1; # a\n  # about c\n  c = 3;\nin b + c\n",
			"Remove unused 'a'", "let\n  # about b\n  b = 2; # b\n  # about c\n  c = 3;\nin b + c\n"},
		{"block comment", "let\n  /* about\n     a */\n  |a = 1;\n  b = 2;\nin b\n", "Remove unused 'a'", "let\n  b = 2;\nin b\n"},
		{"comment apart stays", "let\n  # section\n\n  |a = 1;\n  b = 2;\nin b\n", "Remove unused 'a'", "let\n  # section\n\n  b = 2;\nin b\n"},
		{"shared line comment stays", "let\n  b = 2; |a = 1; # both\nin b\n", "Remove unused 'a'", "let\n  b = 2; # both\nin b\n"},
		{"blank lines merge", "let\n  b = 2;\n\n  |a = 1;\n\n  c = 3;\nin b + c\n", "Remove unused 'a'", "let\n  b = 2;\n\n  c = 3;\nin b + c\n"},
		{"blank line at the end", "let\n  b = 2;\n\n  |a = 1;\nin b\n", "Remove unused 'a'", "let\n  b = 2;\nin b\n"},
		{"crlf", "let\r\n  |a = 1;\r\n  b = 2;\r\nin b\r\n", "Remove unused 'a'", "let\r\n  b = 2;\r\nin b\r\n"},
		{"takes what only it uses", "let\n  b = 1;\n  c = b;\n  |a = c + d;\n  d = 2;\nin d\n",
			"Remove unused 'a' and what only it uses: 'b', 'c'", "let\n  d = 2;\nin d\n"},
		{"inherit name", "x: let inherit (x) |a b; in b", "Remove unused 'a'", "x: let inherit (x) b; in b"},
		{"last inherit name", "x: let inherit (x) b |a; in b", "Remove unused 'a'", "x: let inherit (x) b; in b"},
		{"inherit name on its line", "x: let\n  inherit (x)\n    |a\n    b\n    ;\nin b", "Remove unused 'a'", "x: let\n  inherit (x)\n    b\n    ;\nin b"},
		{"only inherit name", "x: let\n  inherit (x) |a;\n  b = 1;\nin b", "Remove unused 'a'", "x: let\n  b = 1;\nin b"},
		{"inherit source goes too", "let\n  s = { };\n  inherit (s) |a;\n  b = 1;\nin b", "Remove unused 'a' and what only it uses: 's'", "let\n  b = 1;\nin b"},
		{"used underscore name", "let _b = 1; |a = _b; c = 2; in c", "Remove unused 'a'", "let _b = 1; c = 2; in c"},

		{"formal", "{ |a, b, ... }: b", "Remove unused argument 'a'", "{ b, ... }: b"},
		{"only formal", "{ |a, ... }: 1", "Remove unused argument 'a'", "{ ... }: 1"},
		{"formal with default", "{ b, |a ? 1, ... }: b", "Remove unused argument 'a'", "{ b, ... }: b"},
		{"formal, commas first", "{ b\n, |a # about a\n, ...\n}: b", "Remove unused argument 'a'", "{ b\n, ...\n}: b"},
		{"formal, commas last", "{\n  b, # about b\n  # about a\n  |a, # a\n  # about c\n  c,\n  ...\n}: b + c",
			"Remove unused argument 'a'", "{\n  b, # about b\n  # about c\n  c,\n  ...\n}: b + c"},
		{"formal of a private function", "let f = { a, |b ? 1 }: a; in f { a = 1; }", "Remove unused argument 'b'", "let f = { a }: a; in f { a = 1; }"},
		{"formal of an applied function", "({ a, |b ? 1, }: a) { a = 1; }", "Remove unused argument 'b'", "({ a, }: a) { a = 1; }"},
		{"only formal of a private function", "let f = { |b ? 1 }: 2; in f { }", "Remove unused argument 'b'", "let f = { }: 2; in f { }"},

		{"at name after", "{ a, ... }@|args: a", "Remove unused name 'args'", "{ a, ... }: a"},
		{"at name before", "|args@{ a, ... }: a", "Remove unused name 'args'", "{ a, ... }: a"},
		{"at name with blanks", "{ a, ... } @ |args : a", "Remove unused name 'args'", "{ a, ... } : a"},

		{"duplicate", "{\n  a = 1;\n  |a = 1;\n}", "Remove duplicate 'a'", "{\n  a = 1;\n}"},
		{"duplicate inherit", "x: { inherit (x) a |a; }", "Remove duplicate 'a'", "x: { inherit (x) a; }"},
		{"empty let", "|let in 1", "Remove empty let", "1"},
		{"empty inherit", "{\n  |inherit;\n  a = 1;\n}", "Remove empty inherit", "{\n  a = 1;\n}"},
		{"empty inherit from", "let\n  s = { };\nin {\n  |inherit (s);\n  a = 1;\n}", "Remove empty inherit and what only it uses: 's'", "{\n  a = 1;\n}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src, at := cursor(t, tt.src)
			file, tree := parse(t, src)
			got := Unused(file, tree, at)
			if !slices.Equal(titles(got), []string{tt.title}) {
				t.Fatalf("titles = %q, want %q", titles(got), tt.title)
			}
			if out := apply(t, src, got[0]); out != tt.want {
				t.Errorf("got\n%s\nwant\n%s", out, tt.want)
			}
		})
	}
}

func TestUnusedDeclined(t *testing.T) {
	for name, src := range map[string]string{
		"used":                         "let |a = 1; in a",
		"underscore":                   "let |_a = 1; in 1",
		"rec attribute":                "rec { |a = 1; }",
		"plain parameter":              "|x: 1",
		"syntax error":                 "let |a = 1; b = ; in b",
		"callers may pass it":          "{ |a, b }: b",
		"callers may pass a default":   "{ |a ? 1, b }: b",
		"the at name shows it":         "{ |a, ... }@args: f args",
		"used by a default":            "{ |a, b ? a, ... }: b",
		"a caller passes it":           "let f = { a, |b ? 1 }: a; in f { a = 1; b = 2; }",
		"a caller passes a path":       "let f = { a, |b ? 1 }: a; in f { a = 1; b.c = 2; }",
		"a caller inherits it":         "b: let f = { a, |b ? 1 }: a; in f { a = 1; inherit b; }",
		"a caller passes a computed":   "x: let f = { a, |b ? 1 }: a; in f { a = 1; ${x} = 2; }",
		"a caller passes anything":     "x: let f = { a, |b ? 1 }: a; in f x",
		"the function escapes":         "let f = { a, |b ? 1 }: a; in { inherit f; g = f { a = 1; }; }",
		"the function is an attribute": "rec { f = { a, |b ? 1 }: a; g = f { a = 1; }; }",
		"used at name":                 "{ a, ... }@|args: args",
		"duplicate prefix":             "{ a = 1; |a.b = 1; }",
		"duplicate in another set":     "{ a = rec { x = 1; b = x; }; a = { |b = x; }; }",
		"different duplicate":          "{ a = 1; |a = 2; }",
		"duplicate of other source":    "x: y: { inherit (x) a; inherit (y) |a; }",
		"duplicate nobody uses":        "let a = 1; |a = 1; in 2",
		"comment before the comma":     "{ b\n, |a\n# about c\n, c\n, ... }: b + c",
		"comment in an empty let":      "|let /* why */ in 1",
	} {
		t.Run(name, func(t *testing.T) {
			src, at := cursor(t, src)
			file, tree := parse(t, src)
			if got := Unused(file, tree, at); len(got) != 0 {
				t.Errorf("offered %q", titles(got))
			}
		})
	}
}

func TestAllUnused(t *testing.T) {
	for _, tt := range []struct{ name, src, want string }{
		{"several", "let\n  a = 1;\n\n  # two\n  b = a;\n\n  c = 3;\n  d = 4;\nin c\n", "let\n  c = 3;\nin c\n"},
		{"nested", "let\n  a = let b = 1; in 2;\n  c = let d = 1; e = 2; in e;\nin c\n", "let\n  c = let e = 2; in e;\nin c\n"},
		{"let in the body of a let", "let a = 1; in let b = 2; c = 3; in c", "let c = 3; in c"},
		{"both lets", "let a = 1; in let b = 2; in 3", "3"},
		{"inherits", "x: let\n  inherit (x) a b c;\n  inherit (x) d e;\nin b", "x: let\n  inherit (x) b;\nin b"},
		{"ignored", "let\n  a = 1; # nixls: ignore unused-binding\n  b = 2;\n  # deadnix: skip\n  c = 3;\nin 4", "let\n  a = 1; # nixls: ignore unused-binding\n  # deadnix: skip\n  c = 3;\nin 4"},
		{"neighbours on a line", "let\n  a = 1; b = 2; # both\n  c = 3;\nin c", "let\n  c = 3;\nin c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, tree := parse(t, tt.src)
			fix, ok := AllUnused(file, tree)
			if !ok {
				t.Fatal("no fix")
			}
			if out := apply(t, tt.src, fix); out != tt.want {
				t.Errorf("got\n%s\nwant\n%s", out, tt.want)
			}
			if fix.Title != "Remove all unused bindings" {
				t.Errorf("title = %q", fix.Title)
			}
		})
	}
	file, tree := parse(t, "let a = 1; in a")
	if _, ok := AllUnused(file, tree); ok {
		t.Error("offered with nothing unused")
	}
}

type fakeNames struct{}

func (fakeNames) Known(name string) bool {
	return slices.Contains([]string{"ripgrep", "hello", "lib", "config", "python3.14"}, name)
}

func (fakeNames) Commands(name string) []string {
	return map[string][]string{"rg": {"ripgrep"}, "make": {"gnumake", "gnumake42"}, "py": {"python3.14"}}[name]
}

func TestUndefined(t *testing.T) {
	type change struct{ title, want string }
	for _, tt := range []struct {
		name, src string
		want      []change
	}{
		{"lib", "{ pkgs, ... }: |lib.id 1", []change{{"Add argument 'lib'", "{ pkgs, lib, ... }: lib.id 1"}, {"Use 'pkgs.lib'", "{ pkgs, ... }: pkgs.lib.id 1"}}},
		{"pkgs", "{ lib }: |pkgs.x", []change{{"Add argument 'pkgs'", "{ lib, pkgs }: pkgs.x"}}},
		{"config, only dots", "{ ... }: |config.x", []change{{"Add argument 'config'", "{ config, ... }: config.x"}}},
		{"empty formals", "{ }: |lib", []change{{"Add argument 'lib'", "{ lib }: lib"}}},
		{"empty formals, closed up", "{}: |lib", []change{{"Add argument 'lib'", "{lib}: lib"}}},
		{"trailing comma", "{ a, }: a |lib", []change{{"Add argument 'lib'", "{ a, lib, }: a lib"}}},
		{"commas first", "{ a\n, b\n}: a b |lib", []change{{"Add argument 'lib'", "{ a\n, b\n, lib\n}: a b lib"}}},
		{"commas last", "{\n  a,\n  b,\n}:\na b |lib", []change{{"Add argument 'lib'", "{\n  a,\n  b,\n  lib,\n}:\na b lib"}}},
		{"crlf", "{\r\n  a,\r\n  b,\r\n}:\r\na b |lib", []change{{"Add argument 'lib'", "{\r\n  a,\r\n  b,\r\n  lib,\r\n}:\r\na b lib"}}},
		{"commas last, dots", "{\n  a,\n  ...\n}:\na |lib", []change{{"Add argument 'lib'", "{\n  a,\n  lib,\n  ...\n}:\na lib"}}},
		{"package", "{ stdenv }: [ |hello ]", []change{{"Add argument 'hello'", "{ stdenv, hello }: [ hello ]"}}},
		{"package beside pkgs", "{ pkgs }: [ |hello ]", []change{
			{"Use 'pkgs.hello'", "{ pkgs }: [ pkgs.hello ]"},
			{"Add argument 'hello'", "{ pkgs, hello }: [ hello ]"}}},
		{"package in a module", "{ config, pkgs, ... }: [ |hello ]", []change{{"Use 'pkgs.hello'", "{ config, pkgs, ... }: [ pkgs.hello ]"}}},
		{"command", "{ pkgs }: [ |make ]", []change{
			{"Use 'pkgs.gnumake'", "{ pkgs }: [ pkgs.gnumake ]"},
			{"Use 'pkgs.gnumake42'", "{ pkgs }: [ pkgs.gnumake42 ]"}}},
		{"command without pkgs", "{ stdenv }: [ |rg ]", []change{{"Use 'ripgrep' and add it as an argument", "{ stdenv, ripgrep }: [ ripgrep ]"}}},
		{"command, argument there", "{ ripgrep }: [ |rg ]", []change{{"Use 'ripgrep'", "{ ripgrep }: [ ripgrep ]"}}},
		{"command under with", "{ pkgs }: with pkgs; [ |rg ]", []change{{"Use 'ripgrep'", "{ pkgs }: with pkgs; [ ripgrep ]"}}},
		{"command under two withs", "{ pkgs, lib }: with lib; with pkgs; [ |rg ]", []change{{"Use 'ripgrep'", "{ pkgs, lib }: with lib; with pkgs; [ ripgrep ]"}}},
		{"command, name taken", "{ pkgs, ripgrep }: ripgrep (with pkgs; |rg)", []change{{"Use 'pkgs.ripgrep'", "{ pkgs, ripgrep }: ripgrep (with pkgs; pkgs.ripgrep)"}}},
		{"command selected", "{ pkgs }: \"${pkgs.|rg}/bin/rg\"", []change{{"Use 'pkgs.ripgrep'", "{ pkgs }: \"${pkgs.ripgrep}/bin/rg\""}}},
		{"quoted package", "{ pkgs }: pkgs.|py", []change{{"Use 'pkgs.\"python3.14\"'", "{ pkgs }: pkgs.\"python3.14\""}}},
		{"no function", "[ |hello ]", nil},
		{"plain parameter", "x: [ |hello ]", nil},
		{"unknown name", "{ pkgs }: |nosuch", nil},
		{"defined", "{ lib }: |lib", nil},
		{"may come from with", "{ x }: with x; |lib", nil},
		{"would capture a with", "{ x }: [ |lib (with x; lib) ]", nil},
		{"outside the function", "let a = |lib; in { b }: a", nil},
		{"known under with", "{ pkgs }: with pkgs; [ |hello ]", nil},
		{"with of something else", "{ x }: with x; [ |rg ]", nil},
		{"known selected", "{ pkgs }: pkgs.|hello", nil},
		{"syntax error in formals", "{ a b }: |lib", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src, at := cursor(t, tt.src)
			file, tree := parse(t, src)
			var got []change
			for _, fix := range Undefined(file, tree, at, fakeNames{}) {
				got = append(got, change{fix.Title, apply(t, src, fix)})
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestUndefinedInherit(t *testing.T) {
	src, at := cursor(t, "{ a }: { inherit a |lib; }")
	file, tree := parse(t, src)
	got := Undefined(file, tree, at, fakeNames{})
	if len(got) != 1 || got[0].Code != static.CodeBadInherit {
		t.Fatalf("got %+v", got)
	}
	if out := apply(t, src, got[0]); out != "{ a, lib }: { inherit a lib; }" {
		t.Errorf("got %s", out)
	}
}

// Every let of the samples gets unused bindings, and every fix must take out
// exactly what was put in.
func TestSamples(t *testing.T) {
	for _, sample := range syntaxtest.Samples(t) {
		src := string(sample.Src)
		file, tree := parse(t, src)
		for _, fix := range append(Unused(file, tree, whole(tree)), Undefined(file, tree, whole(tree), fakeNames{})...) {
			apply(t, src, fix)
		}
		if fix, ok := AllUnused(file, tree); ok {
			apply(t, src, fix)
			continue
		}
		var added []edit.Edit
		tree.Walk(func(n syntax.Node) bool {
			if entries := n.Entries(); n.Kind() == "let_expression" && len(entries) > 0 {
				line := strings.LastIndexByte(src[:entries[0].StartByte()], '\n') + 1
				added = append(added,
					edit.Edit{Start: line, End: line, Text: "    # about it\n    zz1 = zz2; # beside it\n    zz2 = 1;\n"})
			}
			return true
		})
		if len(added) == 0 {
			continue
		}
		dirty, _ := edit.Apply([]byte(src), added)
		file, tree = parse(t, string(dirty))
		fix, ok := AllUnused(file, tree)
		if !ok {
			t.Errorf("%s: no fix", sample.Name)
			continue
		}
		if out := apply(t, string(dirty), fix); out != src {
			t.Errorf("%s: got\n%s", sample.Name, out)
		}
		for _, fix := range Unused(file, tree, whole(tree)) {
			apply(t, string(dirty), fix)
		}
	}
}
