package rewrite

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// table answers for the environments it lists, by their text. A name that ends in
// '?' is unknown, and one that is not listed is absent.
type table map[string]string

func (t table) Has(env syntax.Node, name string) Answer {
	listed, ok := t[env.Text()]
	names := strings.Fields(listed)
	switch {
	case !ok || slices.Contains(names, name+"?"):
		return Unknown
	case slices.Contains(names, name):
		return Yes
	}
	return No
}

var names = table{
	"pkgs":                 "hello curl git python3Packages python3 lib unsure? or",
	"(pkgs)":               "hello",
	"pkgs.python3Packages": "numpy hello",
	"python3Packages":      "numpy",
	"lib":                  "mkIf types id curl unsure?",
	"lib.types":            "str int listOf",
	"outer":                "pkgs hello",
	"other":                "x",
	`pkgs."a b"`:           "x",
	"import ./x.nix":       "x",
}

func parse(t testing.TB, src string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree, scopes.Analyze(tree)
}

// a rule is one row of a table test. The cursor is at the '|' of src, and want is
// empty when the rewrite must be refused.
type rule struct{ name, src, want string }

type action func(*syntax.Tree, *scopes.File, syntax.Position) (Rewrite, bool)

func check(t *testing.T, rules []rule, title string, rewrite action) {
	t.Helper()
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			at := strings.IndexByte(r.src, '|')
			src := r.src[:at] + r.src[at+1:]
			tree, file := parse(t, src)
			if n := tree.ErrorCount(); n > 0 && r.want != "" {
				t.Fatalf("%d syntax errors in %s", n, src)
			}
			got, ok := rewrite(tree, file, tree.PositionAt(at))
			if !ok {
				if r.want != "" {
					t.Fatalf("refused, want\n%s", r.want)
				}
				return
			}
			out, applied := edit.Apply([]byte(src), got.Edits)
			if !applied {
				t.Fatalf("edits do not apply: %v", got.Edits)
			}
			if string(out) != r.want {
				t.Fatalf("got\n%s\nwant\n%s", out, r.want)
			}
			if !strings.Contains(got.Title, title) {
				t.Errorf("title %q lacks %q", got.Title, title)
			}
			after, afterFile := parse(t, string(out))
			if n := after.ErrorCount(); n > 0 {
				t.Errorf("%d syntax errors in %s", n, out)
			}
			before, now := meanings(tree, file, names), meanings(after, afterFile, names)
			if !sameMeaning(got, before, now) {
				t.Errorf("names resolved to\n%q\nand now to\n%q", before, now)
			}
		})
	}
}

func replaceWith(tree *syntax.Tree, file *scopes.File, at syntax.Position) (Rewrite, bool) {
	return ReplaceWith(tree, file, at, names)
}

func TestReplaceWith(t *testing.T) {
	check(t, []rule{
		{"list", "{ pkgs }: |with pkgs; [ hello curl ]", "{ pkgs }: [ pkgs.hello pkgs.curl ]"},
		{"cursor on the environment", "{ pkgs }: with pkgs|; [ hello ]", "{ pkgs }: [ pkgs.hello ]"},
		{"cursor in the body", "{ pkgs }: with pkgs; [ he|llo ]", ""},
		{"select path", "{ pkgs }: |with pkgs.python3Packages; [ numpy ]", "{ pkgs }: [ pkgs.python3Packages.numpy ]"},
		{"lib.types", "{ lib }: |with lib.types; listOf str", "{ lib }: lib.types.listOf lib.types.str"},
		{"quoted path", `{ pkgs }: |with pkgs."a b"; x`, `{ pkgs }: pkgs."a b".x`},
		{"parentheses around the environment", "{ pkgs }: |with (pkgs); hello", "{ pkgs }: pkgs.hello"},
		{"environment is a call", "|with import ./x.nix; x", ""},
		{"unknown environment", "{ q }: |with q; hello", ""},
		{"unknown name", "{ pkgs }: |with pkgs; [ hello unsure ]", ""},
		{"undefined name", "{ pkgs }: |with pkgs; [ hello nowhere ]", "{ pkgs }: [ pkgs.hello nowhere ]"},

		{"let wins", "{ pkgs }: |with pkgs; let curl = 1; in [ hello curl ]", "{ pkgs }: let curl = 1; in [ pkgs.hello curl ]"},
		{"argument wins", "{ pkgs, git }: |with pkgs; [ hello git ]", "{ pkgs, git }: [ pkgs.hello git ]"},
		{"rec wins", "{ pkgs }: |with pkgs; rec { git = 1; a = [ git hello ]; }", "{ pkgs }: rec { git = 1; a = [ git pkgs.hello ]; }"},
		{"plain set binds nothing", "{ pkgs }: |with pkgs; { git = 1; a = git; }", "{ pkgs }: { git = 1; a = pkgs.git; }"},
		{"global wins", "{ pkgs }: |with pkgs; map toString [ hello ]", "{ pkgs }: map toString [ pkgs.hello ]"},

		{"inner with wins", "{ pkgs, lib }: |with pkgs; with lib; [ curl id hello ]", "{ pkgs, lib }: with lib; [ curl id pkgs.hello ]"},
		{"inner with has it all", "{ pkgs, lib }: |with pkgs; with lib; [ curl id ]", "{ pkgs, lib }: with lib; [ curl id ]"},
		{"inner with is not sure", "{ pkgs, lib }: |with pkgs; with lib; [ unsure ]", ""},
		{"inner environment", "{ pkgs }: |with pkgs; with python3Packages; [ numpy ]", "{ pkgs }: with pkgs.python3Packages; [ numpy ]"},
		{"outer with keeps its names", "{ pkgs, lib }: with pkgs; |with lib; [ curl id hello ]", "{ pkgs, lib }: with pkgs; [ lib.curl lib.id hello ]"},
		{"outer with is not asked", "{ pkgs, q }: with q; |with pkgs; hello", "{ pkgs, q }: with q; pkgs.hello"},
		{"environment from an outer with", "{ outer }: with outer; |with pkgs; hello", "{ outer }: with outer; pkgs.hello"},
		{"environment hidden by an inner with", "{ outer, other }: with outer; |with pkgs; with outer; curl", ""},
		{"name beside an inner with", "{ outer }: with outer; |with pkgs; (with outer; hello) curl", "{ outer }: with outer; (with outer; hello) pkgs.curl"},
		{"environment not hidden by an inner with", "{ outer, other }: with outer; |with pkgs; with other; hello", "{ outer, other }: with outer; with other; pkgs.hello"},

		{"shadowed by let", "{ pkgs }: |with pkgs; let pkgs = 1; in hello", ""},
		{"shadowed by an argument", "{ pkgs }: |with pkgs; pkgs: hello", ""},
		{"shadowed by rec", "{ pkgs }: |with pkgs; rec { pkgs = 1; a = hello; }", ""},
		{"shadowed where nothing uses it", "{ pkgs }: |with pkgs; [ hello (pkgs: pkgs) ]", "{ pkgs }: [ pkgs.hello (pkgs: pkgs) ]"},
		{"self-reference", "{ pkgs }: |with pkgs; pkgs.git", "{ pkgs }: pkgs.git"},

		{"inherit", "{ pkgs }: |with pkgs; { inherit hello; }", "{ pkgs }: { inherit (pkgs) hello; }"},
		{"inherit several", "{ pkgs }: |with pkgs; {\n  inherit\n    hello # greets\n    curl\n    ;\n}", "{ pkgs }: {\n  inherit\n    (pkgs) hello # greets\n    curl\n    ;\n}"},
		{"inherit with other names", "{ pkgs, a, b }: |with pkgs; {\n  inherit a hello b git; # all\n}", "{ pkgs, a, b }: {\n  inherit a b; # all\n  inherit (pkgs) hello git;\n}"},
		{"inherit on one line", "{ pkgs, a }: |with pkgs; { inherit hello a; }", "{ pkgs, a }: { inherit a; inherit (pkgs) hello; }"},
		{"inherit on many lines", "{ pkgs, a, b }: |with pkgs; {\n  inherit\n    a\n    hello\n    git\n    b\n    ;\n}", "{ pkgs, a, b }: {\n  inherit\n    a\n    b\n    ;\n  inherit (pkgs) hello git;\n}"},
		{"inherit after a comment", "{ pkgs, a }: |with pkgs; {\n  inherit a # first\n    hello;\n}", "{ pkgs, a }: {\n  inherit a # first\n    ;\n  inherit (pkgs) hello;\n}"},
		{"inherit quoted", `{ pkgs, a }: |with pkgs; { inherit a "hello"; }`, `{ pkgs, a }: { inherit a; inherit (pkgs) "hello"; }`},
		{"inherit in let", "{ pkgs }: |with pkgs; let inherit hello; in hello", "{ pkgs }: let inherit (pkgs) hello; in hello"},
		{"inherit where rec hides the environment", "{ pkgs }: |with pkgs; rec { inherit hello; pkgs = 1; }", ""},
		{"inherit where a set names the environment", "{ pkgs }: |with pkgs; { inherit hello; pkgs = 1; }", "{ pkgs }: { inherit (pkgs) hello; pkgs = 1; }"},
		{"inherit from a name", "{ pkgs }: |with pkgs; { inherit (python3) x; }", "{ pkgs }: { inherit (pkgs.python3) x; }"},

		{"application", "{ pkgs }: |with pkgs; hello curl { a = git; }", "{ pkgs }: pkgs.hello pkgs.curl { a = pkgs.git; }"},
		{"select", "{ pkgs }: |with pkgs; python3.pkgs.x or git", "{ pkgs }: pkgs.python3.pkgs.x or pkgs.git"},
		{"has", "{ pkgs }: |with pkgs; hello ? git", "{ pkgs }: pkgs.hello ? git"},
		{"minus", "{ pkgs }: |with pkgs; -hello - -git", "{ pkgs }: -pkgs.hello - -pkgs.git"},
		{"or as an argument", "{ pkgs }: |with pkgs; [ (hello or) ]", ""},
		{"string", "{ pkgs }: |with pkgs; \"${hello}/bin ''${curl}\"", "{ pkgs }: \"${pkgs.hello}/bin ''${pkgs.curl}\""},
		{"indented string", "{ pkgs }: |with pkgs; ''\n  ${hello} ''${curl}\n''", "{ pkgs }: ''\n  ${pkgs.hello} ''${curl}\n''"},
		{"path", "{ pkgs }: |with pkgs; ./a/${hello}", "{ pkgs }: ./a/${pkgs.hello}"},
		{"computed name", "{ pkgs }: |with pkgs; { ${hello} = 1; }", "{ pkgs }: { ${pkgs.hello} = 1; }"},
		{"default argument", "{ pkgs }: |with pkgs; { a ? hello }: a", "{ pkgs }: { a ? pkgs.hello }: a"},

		{"comments", "{ pkgs }: |with pkgs; # tools\n[\n  hello # greets\n  /* gets */ curl\n]", "{ pkgs }: # tools\n[\n  pkgs.hello # greets\n  /* gets */ pkgs.curl\n]"},
		{"comment inside the with", "{ pkgs }: |with /* all */ pkgs; hello", ""},
		{"own line", "{ pkgs }:\n{\n  a =\n    |with pkgs;\n    [\n      hello\n    ];\n}", "{ pkgs }:\n{\n  a =\n    [\n      pkgs.hello\n    ];\n}"},
		{"no blanks", "{pkgs}:{a=|with pkgs;[hello];b=(with pkgs;hello);}", "{pkgs}:{a=[pkgs.hello];b=(with pkgs;hello);}"},
		{"no blank before the body", "{ pkgs }: if true then |with pkgs;hello else 1", "{ pkgs }: if true then pkgs.hello else 1"},
		{"carriage returns", "{ pkgs }:\r\n|with pkgs;\r\n[\r\n  hello\r\n]\r\n", "{ pkgs }:\r\n[\r\n  pkgs.hello\r\n]\r\n"},
		{"syntax error", "{ pkgs }: { a = |with pkgs; [ hello ]; b = ; }", ""},
	}, "", replaceWith)
}

func TestReplaceUnusedWith(t *testing.T) {
	check(t, []rule{
		{"nothing used", "{ pkgs }: |with pkgs; [ 1 ]", "{ pkgs }: [ 1 ]"},
		{"only bound names", "{ pkgs, a }: |with pkgs; [ a pkgs.hello ]", "{ pkgs, a }: [ a pkgs.hello ]"},
		{"environment is a call", "|with import ./x.nix; [ 1 ]", "[ 1 ]"},
		{"names of an inner with", "{ pkgs, lib }: |with pkgs; with lib; id", "{ pkgs, lib }: with lib; id"},
		{"names of an outer with", "{ pkgs, lib }: with pkgs; |with lib; hello", "{ pkgs, lib }: with pkgs; hello"},
	}, "Remove unused with", replaceWith)
}

func TestUseWith(t *testing.T) {
	check(t, []rule{
		{"after a colon", "{ pkgs }: x:|[ pkgs.hello pkgs.curl pkgs.git ]", "{ pkgs }: x: with pkgs; [ hello curl git ]"},
		{"after a keyword", "{ pkgs }: let x = 1; in|[ pkgs.hello pkgs.curl pkgs.git ]", "{ pkgs }: let x = 1; in with pkgs; [ hello curl git ]"},
		{"after an equals sign", "{ pkgs }: { x=|[ pkgs.hello pkgs.curl pkgs.git ]; }", "{ pkgs }: { x=with pkgs; [ hello curl git ]; }"},
		{"list", "{ pkgs }: [ pkgs.hello |pkgs.curl pkgs.git ]", "{ pkgs }: with pkgs; [ hello curl git ]"},
		{"lines", "{ pkgs }: {\n  a = [|\n    pkgs.hello # greets\n    pkgs.curl\n    pkgs.git\n  ];\n}", "{ pkgs }: {\n  a = with pkgs; [\n    hello # greets\n    curl\n    git\n  ];\n}"},
		{"longer path", "{ lib }: [ |lib.types.str lib.types.int lib.types.listOf ]", "{ lib }: with lib.types; [ str int listOf ]"},
		{"two elements", "{ pkgs }: [ |pkgs.hello pkgs.curl ]", ""},
		{"other elements", "{ pkgs }: [ |pkgs.hello pkgs.curl 1 ]", ""},
		{"other set", "{ pkgs, lib }: [ |pkgs.hello pkgs.curl lib.git ]", ""},
		{"other depth", "{ pkgs }: [ |pkgs.hello pkgs.curl pkgs.python3Packages.numpy ]", ""},
		{"default", "{ pkgs }: [ |pkgs.hello pkgs.curl (pkgs.git or 1) ]", ""},
		{"bound by let", "{ pkgs }: let git = 1; in [ |pkgs.hello pkgs.curl pkgs.git ]", ""},
		{"bound by an argument", "{ pkgs, git }: [ |pkgs.hello pkgs.curl pkgs.git ]", ""},
		{"bound by rec", "{ pkgs }: rec { git = [ |pkgs.hello pkgs.curl pkgs.git ]; }", ""},
		{"plain set binds nothing", "{ pkgs }: { git = [ |pkgs.hello pkgs.curl pkgs.git ]; }", "{ pkgs }: { git = with pkgs; [ hello curl git ]; }"},
		{"global", "{ pkgs }: [ |pkgs.hello pkgs.curl pkgs.toString ]", ""},
		{"position", "{ pkgs }: [ |pkgs.hello pkgs.curl pkgs.__curPos ]", ""},
		{"below another with", "{ pkgs, lib }: with lib; [ |pkgs.hello pkgs.curl pkgs.git ]", "{ pkgs, lib }: with lib; with pkgs; [ hello curl git ]"},
		{"quoted name", `{ pkgs }: [ |pkgs.hello pkgs.curl pkgs."git" ]`, ""},
		{"comment in an element", "{ pkgs }: [ |pkgs.hello pkgs.curl pkgs./* c */git ]", ""},
		{"operand", "{ pkgs }: [ 1 ] ++ [ |pkgs.hello pkgs.curl pkgs.git ]", "{ pkgs }: [ 1 ] ++ (with pkgs; [ hello curl git ])"},
		{"argument", "{ pkgs, f }: f [ |pkgs.hello pkgs.curl pkgs.git ] 1", "{ pkgs, f }: f (with pkgs; [ hello curl git ]) 1"},
		{"nested list", "{ pkgs }: [ [ |pkgs.hello pkgs.curl pkgs.git ] ]", "{ pkgs }: [ (with pkgs; [ hello curl git ]) ]"},
		{"parentheses", "{ pkgs }: ([ |pkgs.hello pkgs.curl pkgs.git ])", "{ pkgs }: (with pkgs; [ hello curl git ])"},
	}, "Use 'with ", UseWith)
}

func TestInherit(t *testing.T) {
	inherit := func(tree *syntax.Tree, _ *scopes.File, at syntax.Position) (Rewrite, bool) { return Inherit(tree, at) }
	check(t, []rule{
		{"to inherit", "{ foo }: { |x = foo.x; }", "{ foo }: { inherit (foo) x; }"},
		{"longer path", "{ foo }: { |x = foo.a.x; }", "{ foo }: { inherit (foo.a) x; }"},
		{"quoted", `{ foo }: { |"a b" = foo."a b"; }`, `{ foo }: { inherit (foo) "a b"; }`},
		{"other name", "{ foo }: { |x = foo.y; }", ""},
		{"path of names", "{ foo }: { |a.x = foo.x; }", ""},
		{"default", "{ foo }: { |x = foo.x or 1; }", ""},
		{"computed", "{ foo }: { |x = foo.${\"y\" + \"x\"}; }", ""},
		{"variable", "{ x }: { |x = x; }", ""},
		{"comment", "{ foo }: { |x = /* c */ foo.x; }", ""},
		{"comment behind", "{ foo }: {\n  |x = foo.x; # c\n}", "{ foo }: {\n  inherit (foo) x; # c\n}"},
		{"in rec", "{ foo }: rec { |x = foo.x; y = x; }", "{ foo }: rec { inherit (foo) x; y = x; }"},
		{"in rec with the source", "rec { foo = { x = 1; }; |x = foo.x; }", "rec { foo = { x = 1; }; inherit (foo) x; }"},
		{"in let", "{ foo }: let |x = foo.x; in x", "{ foo }: let inherit (foo) x; in x"},
	}, "Write as 'inherit (", inherit)
	check(t, []rule{
		{"from inherit", "{ foo }: { |inherit (foo) x; }", "{ foo }: { x = foo.x; }"},
		{"from a longer path", "{ foo }: { inherit (foo.a) |x; }", "{ foo }: { x = foo.a.x; }"},
		{"from quoted", `{ foo }: { |inherit (foo) "a b"; }`, `{ foo }: { "a b" = foo."a b"; }`},
		{"from two names", "{ foo }: { |inherit (foo) x y; }", ""},
		{"from no names", "{ foo }: { |inherit (foo); }", ""},
		{"from a call", "{ foo }: { |inherit (foo 1) x; }", ""},
		{"from a plain inherit", "{ x }: { |inherit x; }", ""},
		{"from inherit in rec", "rec { foo = { x = 1; }; |inherit (foo) x; }", "rec { foo = { x = 1; }; x = foo.x; }"},
		{"from a commented inherit", "{ foo }: { |inherit (foo) /* c */ x; }", ""},
	}, "Write as 'x = foo.", func(tree *syntax.Tree, file *scopes.File, at syntax.Position) (Rewrite, bool) {
		r, ok := Inherit(tree, at)
		r.Title = strings.ReplaceAll(r.Title, `"a b"`, "x")
		return r, ok
	})
}

func TestNest(t *testing.T) {
	nest := func(tree *syntax.Tree, _ *scopes.File, at syntax.Position) (Rewrite, bool) { return Nest(tree, at) }
	check(t, []rule{
		{"two names", "{ |a.b = 1; }", "{ a = { b = 1; }; }"},
		{"three names", "{ a|.b.c = 1; }", "{ a = { b.c = 1; }; }"},
		{"one name", "{ |a = 1; }", ""},
		{"cursor in the value", "{ a.b = |1; }", ""},
		{"names inside", "{ b }: rec { x = 1; |a.b = [ a b x ]; }", "{ b }: rec { x = 1; a = { b = [ a b x ]; }; }"},
		{"in let", "let |a.b = 1; in a", "let a = { b = 1; }; in a"},
		{"computed second", "{ k }: { |a.${k} = 1; }", "{ k }: { a = { ${k} = 1; }; }"},
		{"computed first", "{ k }: { |${k}.a = 1; }", ""},
		{"merges with a path", "{ |a.b = 1; a.c = 2; }", "{ a = { b = 1; }; a.c = 2; }"},
		{"merges with a set", "{ a = { c = 2; }; |a.b = 1; }", "{ a = { c = 2; }; a = { b = 1; }; }"},
		{"rec elsewhere", "{ a = rec { c = 2; }; |a.b = 1; }", ""},
		{"other value elsewhere", "{ x }: { a = x; |a.b = 1; }", ""},
		{"inherited elsewhere", "{ a }: { inherit a; |a.b = 1; }", ""},
		{"rec elsewhere through a parent", "{ s = { |a.b = 1; }; s.a = rec { c = 2; }; }", ""},
		{"rec elsewhere under another name", "{ s = { |a.b = 1; }; t.a = rec { c = 2; }; }", "{ s = { a = { b = 1; }; }; t.a = rec { c = 2; }; }"},
		{"comment in the path", "{ |a./* c */b = 1; }", ""},
		{"value on lines", "{\n  |a.b = [\n    1 # one\n  ]; # c\n}", "{\n  a = { b = [\n    1 # one\n  ]; }; # c\n}"},
	}, "Write as 'a = { ", nest)
}

func TestFlatten(t *testing.T) {
	flatten := func(tree *syntax.Tree, _ *scopes.File, at syntax.Position) (Rewrite, bool) { return Flatten(tree, at) }
	check(t, []rule{
		{"one binding", "{ |a = { b = 1; }; }", "{ a.b = 1; }"},
		{"lines", "{\n  |a = {\n    b = 1;\n  };\n}", "{\n  a.b = 1;\n}"},
		{"path inside", "{ |a = { b.c = 1; }; }", "{ a.b.c = 1; }"},
		{"path outside", "{ x.|a = { b = 1; }; }", "{ x.a.b = 1; }"},
		{"computed inside", "{ k }: { |a = { ${k} = 1; }; }", "{ k }: { a.${k} = 1; }"},
		{"cursor inside", "{ a = { |b = 1; }; }", ""},
		{"two bindings", "{ |a = { b = 1; c = 2; }; }", ""},
		{"no binding", "{ |a = { }; }", ""},
		{"inherit", "{ b }: { |a = { inherit b; }; }", ""},
		{"rec inside", "{ |a = rec { b = 1; }; }", ""},
		{"rec inside that uses its own name", "{ b }: { |a = rec { b = b; }; }", ""},
		{"rec outside", "{ b }: rec { |a = { b = [ a b ]; }; }", "{ b }: rec { a.b = [ a b ]; }"},
		{"merges", "{ |a = { b = 1; }; a.c = 2; }", "{ a.b = 1; a.c = 2; }"},
		{"rec elsewhere", "{ |a = { b = 1; }; a = rec { c = 2; }; }", ""},
		{"comment", "{\n  |a = {\n    # why\n    b = 1;\n  };\n}", ""},
		{"comment behind", "{\n  |a = {\n    b = 1; # why\n  };\n}", ""},
		{"comment in the value", "{ |a = { b = [ /* c */ ]; }; }", "{ a.b = [ /* c */ ]; }"},
	}, ".b", func(tree *syntax.Tree, file *scopes.File, at syntax.Position) (Rewrite, bool) {
		r, ok := flatten(tree, file, at)
		r.Title = strings.ReplaceAll(r.Title, ".${k}", ".b")
		return r, ok
	})
}

func TestAt(t *testing.T) {
	tree, file := parse(t, "{ pkgs }: { a.b = { c = 1; }; }")
	var titles []string
	for _, r := range At(tree, file, tree.PositionAt(12), names) {
		titles = append(titles, r.Title)
	}
	want := []string{"Write as 'a = { b = ...; };'", "Write as 'a.b.c = ...;'"}
	if !slices.Equal(titles, want) {
		t.Errorf("got %q, want %q", titles, want)
	}
	if got := At(nil, nil, syntax.Position{}, names); len(got) > 0 {
		t.Errorf("no tree gave %v", got)
	}
}

func TestManyWiths(t *testing.T) {
	src := "{ pkgs, lib }: with pkgs; " + strings.Repeat("with lib; ", maxWiths+1) + "hello"
	tree, file := parse(t, src)
	if _, ok := replaceWith(tree, file, tree.PositionAt(15)); ok {
		t.Error("looked through more withs than maxWiths")
	}
}

func TestKnown(t *testing.T) {
	src := "{ pkgs, lib }: [ builtins pkgs pkgs.python3Packages lib ]"
	tree, file := parse(t, src)
	list := syntax.List{Node: tree.Body().ChildByFieldName("body")}
	envs := list.Elements()
	old, err := dialect.Parse("nix 2.18")
	if err != nil {
		t.Fatal(err)
	}
	k := Known{File: file}
	for _, tc := range []struct {
		env  int
		name string
		want Answer
	}{
		{0, "readFile", Yes}, {0, "mkIf", No},
		{1, "hello", Yes}, {1, "surelyNotAPackage", Unknown},
		{2, "numpy", Unknown}, {3, "mkIf", Yes}, {3, "surelyNotInLib", Unknown},
	} {
		if got := k.Has(envs[tc.env], tc.name); got != tc.want {
			t.Errorf("%s in %s: %v, want %v", tc.name, envs[tc.env].Text(), got, tc.want)
		}
	}
	k.File = scopes.AnalyzeIn(old, tree)
	if got := k.Has(envs[0], "warn"); got != Unknown {
		t.Errorf("a builtin of a later release: %v", got)
	}
}

// TestSameValue evaluates programs before and after each rewrite.
func TestSameValue(t *testing.T) {
	if _, err := exec.LookPath("nix-instantiate"); err != nil {
		t.Skip("needs nix-instantiate")
	}
	state := t.TempDir()
	has := table{"p": "a b c f or", "q": "b", "p.s": "d e g", "s": "d e g"}
	for _, src := range []string{
		"with p; [ a b c (f a) (-a) \"${toString b}\" (a.x or b) (p ? a) ]",
		"with p; with q; [ b ]",
		"with p; let inherit a b; z = 1; in { inherit c z; y = a; }",
		"with p; rec { inherit a; b = a; r = [ b c ]; }",
		"with p; with p.s; [ d e a ]",
		"with p.s; { inherit d; w = e; }",
		"[ p.a p.b p.c ] ++ [ p.s.d p.s.e p.s.g ]",
		"rec { a = p.a; b = a; p = { a = 9; }; }",
		"{ x.y = 1; x.z = 2; x = { w = 3; }; }",
		"let k = \"kk\"; in { x.${k} = 1; x = { w = 3; }; v = { ${k} = 2; }; }",
		"rec { x = 5; y = { x = x; }; z.w = x; }",
		"let x.y = 1; x.z = 2; in x",
	} {
		src = "let p = { a = 1; b = 2; c = 3; f = x: x + 1; s = { d = 4; e = 5; g = 6; }; }; q = { b = 7; }; in " + src
		tree, file := parse(t, src)
		want, ok := nix(t, state, src, "--eval", "--strict")
		if !ok {
			t.Fatalf("%s does not evaluate: %s", src, want)
		}
		seen := map[string]bool{}
		for off := strings.Index(src, " in ") + 4; off < len(src); off++ {
			for _, r := range At(tree, file, tree.PositionAt(off), has) {
				out, _ := edit.Apply([]byte(src), r.Edits)
				if seen[string(out)] {
					continue
				}
				seen[string(out)] = true
				if got, _ := nix(t, state, string(out), "--eval", "--strict"); got != want {
					t.Errorf("%s gives %s, and %s gives %s", src, want, out, got)
				}
			}
		}
		if len(seen) == 0 {
			t.Errorf("no rewrite in %s", src)
		}
	}
}

// nix runs nix-instantiate on src. Calls share the state directory, because making one
// takes three times as long as reading a file.
func nix(t testing.TB, state, src string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "nix-instantiate", append(args, "--extra-experimental-features", "pipe-operators", "-")...)
	cmd.Env = append(cmd.Environ(), "HOME="+state, "NIX_STATE_DIR="+state)
	cmd.Stdin = strings.NewReader(src)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return stderr.String(), false
	}
	return string(out), true
}
