package scopes

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// sourcesAt analyzes src without its "|", which marks the cursor.
func sourcesAt(t *testing.T, marked string) (string, []NameSource) {
	t.Helper()
	at := strings.Index(marked, "|")
	src := marked[:at] + marked[at+1:]
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return src, Analyze(tree).NameSources(tree.PositionAt(at))
}

func TestNameSources(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"argument", "x: |x", "argument of this function"},
		{"formal", "{ lib, ... }:\n|lib", "argument of this function"},
		{"at pattern", "{ ... }@args: |args", "argument of this function"},
		{"formal default", "{ a, b ? |a }: b", "argument of this function"},
		{"outer argument", "\nx:\ny: |x", "argument of the function on line 2"},
		{"let", "let\n  a = 1;\nin |a", "let binding on line 2"},
		{"cursor after the name", "let\n  a = 1;\nin a|", "let binding on line 2"},
		{"let with a path", "let\n  a.b = 1;\n  a.c = 2;\nin |a", "let binding on line 2"},
		{"let shadows with", "let a = 1; in with x; |a", "let binding on line 1"},
		{"rec", "rec {\n  a = 1;\n  b = |a;\n}", "attribute of the same set on line 2"},
		{"inherit from", "{ lib }: let\n  inherit (lib) x y;\nin |x", "from `inherit (lib) x;` on line 2"},
		{"bare inherit", "a: let\n  inherit a;\nin |a", "from `inherit a;` on line 2"},
		{"name in an inherit", "a: { inherit |a; }", "argument of this function"},
		{"long inherit", "let inherit (import ./some/very/long/path/to/a/file.nix { }) x; in |x", "from `inherit (…) x;` on line 1"},
		{"builtin", "|map", "built in"},
		{"builtins", "|builtins.map", "built in"},

		{"with", "pkgs:\n\nwith pkgs; [ |git ]", "from `with pkgs;` on line 3"},
		{"two withs", "{ lib, pkgs }:\nwith lib;\nwith pkgs; |git",
			"The first of these that has it wins:\n\n1. from `with pkgs;` on line 3\n2. from `with lib;` on line 2"},
		{"environment is outside its own with", "{ a }: with a; with |b; c", "from `with a;` on line 1"},
		{"set that has it", "pkgs: with pkgs; with { x = 1; }; |x", "from `with { x = 1; };` on line 1"},
		{"set that lacks it", "pkgs: with pkgs; with { y = 1; }; |x", "from `with pkgs;` on line 1"},
		{"set further out that has it", "pkgs: with pkgs; with { x = 1; }; with lib; |x",
			"The first of these that has it wins:\n\n1. from `with lib;` on line 1\n2. from `with { x = 1; };` on line 1"},
		{"named set", "pkgs: let s = { y = 1; }; in with pkgs; with s; |x", "from `with pkgs;` on line 1"},
		{"set with a computed name", "k: with { ${k} = 1; }; |x", "from `with { ${k} = 1; };` on line 1"},
		{"merged sets", "a: with { y = 1; } // a; |x", "from `with { y = 1; } // a;` on line 1"},

		{"undefined", "|x", ""},
		{"undefined below a known set", "with { y = 1; }; |x", ""},
		{"definition", "let |a = 1; in a", ""},
		{"attribute", "a: a.|b", ""},
		{"number", "|1", ""},
		{"syntax error", "let a = 1; in [ |a (", ""},
		{"too many withs", "a: " + strings.Repeat("with a; ", 9) + "|x", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, sources := sourcesAt(t, tt.src)
			if got := SourcesMarkdown(sources, nil); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestNameSourceRange(t *testing.T) {
	tests := []struct {
		src, want string
		kind      NameSourceKind
	}{
		{"pkgs: with pkgs; |git", "with pkgs", SourceWith},
		{"with (import ./x.nix); |git", "with (import ./x.nix)", SourceWith},
		{"lib: let inherit (lib) x y; in |y", "y", SourceInherit},
		{"let foo = 1; in |foo", "foo", SourceLet},
		{"rec { foo = 1; b = |foo; }", "foo", SourceRecAttr},
		{"{ foo }: |foo", "foo", SourceArgument},
	}
	for _, tt := range tests {
		src, sources := sourcesAt(t, tt.src)
		if len(sources) != 1 {
			t.Errorf("%s: %+v, want one source", tt.src, sources)
			continue
		}
		s := sources[0]
		if got := src[s.Range.Start.Character:s.Range.End.Character]; got != tt.want || s.Kind != tt.kind {
			t.Errorf("%s: %d %q, want %d %q", tt.src, s.Kind, got, tt.kind, tt.want)
		}
	}
}

func TestSourcesMarkdownLinks(t *testing.T) {
	link := func(syntax.Range) string { return "file:///a b.nix#L1" }
	_, with := sourcesAt(t, "pkgs: with pkgs; |git")
	if got, want := SourcesMarkdown(with, link), "[from `with pkgs;` on line 1](<file:///a b.nix#L1>)"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	_, builtin := sourcesAt(t, "|map")
	if got := SourcesMarkdown(builtin, link); got != "built in" {
		t.Errorf("builtin = %q", got)
	}
}
