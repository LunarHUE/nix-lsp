package rename

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func analyze(t testing.TB, src string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree, scopes.Analyze(tree)
}

// renameAt renames the symbol at the byte offset at.
func renameAt(t testing.TB, src string, at int, newName string) (string, error) {
	t.Helper()
	tree, file := analyze(t, src)
	symbol, err := Prepare(tree, file, tree.PositionAt(at))
	if err != nil {
		return "", err
	}
	if symbol == nil {
		return "", refuse("nothing here")
	}
	result, err := symbol.Rename(context.Background(), newName)
	if err != nil {
		return "", err
	}
	out, ok := edit.Apply([]byte(src), result.Edits)
	if !ok {
		t.Fatalf("%s: edits overlap: %v", src, result.Edits)
	}
	return string(out), nil
}

// cut removes the '|' that marks the cursor.
func cut(t testing.TB, marked string) (string, int) {
	t.Helper()
	at := strings.Index(marked, "|")
	if at < 0 {
		t.Fatalf("no cursor in %q", marked)
	}
	return marked[:at] + marked[at+1:], at
}

func TestRename(t *testing.T) {
	for _, tt := range []struct{ src, to, want string }{
		// Every kind of variable, from a definition and from a use.
		{`let |x = 1; in x + x`, "n", `let n = 1; in n + n`},
		{`let x = 1; y = x; in |x`, "n", `let n = 1; y = n; in n`},
		{`let x| = 1; in x`, "n", `let n = 1; in n`},
		{`let |x.a = 1; x.b = 2; in x.a`, "n", `let n.a = 1; n.b = 2; in n.a`},
		{`|x: x.x`, "n", `n: n.x`},
		{`{ a, ... }@|args: args.a`, "n", `{ a, ... }@n: n.a`},
		{`args@{ a, ... }: |args`, "n", `n@{ a, ... }: n`},
		{`let { |x = 1; body = x; }`, "n", `let { n = 1; body = n; }`},
		// Inner variables of the same name stay.
		{`let |x = 1; in [ x (x: x) (let x = 2; in x) ]`, "n", `let n = 1; in [ n (x: x) (let x = 2; in x) ]`},
		{`let |x = 1; in { x = x; y.x = x; }.x`, "n", `let n = 1; in { x = n; y.x = n; }.x`},
		// Interpolations.
		{"let |x = \"a\"; in \"${x} $x ${\"${x}\"}\" + ''${x}'' + ./${x}/b", "n", "let n = \"a\"; in \"${n} $x ${\"${n}\"}\" + ''${n}'' + ./${n}/b"},
		{`let |x = "a"; in { ${x} = 1; "${x}b" = 2; }.${x}`, "n", `let n = "a"; in { ${n} = 1; "${n}b" = 2; }.${n}`},
		// An inherit that uses the variable keeps the name it defines.
		{`let |x = 1; in { inherit x; }`, "n", `let n = 1; in { x = n; }`},
		{`let x = 1; in { inherit |x; }`, "n", `let n = 1; in { x = n; }`},
		{`let |x = 1; in { inherit a x b; }`, "n", `let n = 1; in { inherit a; x = n; inherit b; }`},
		{`let |x = 1; in { inherit x b; }`, "n", `let n = 1; in { x = n; inherit b; }`},
		{`let |x = 1; in { inherit a x; }`, "n", `let n = 1; in { inherit a; x = n; }`},
		{`let |x = 1; in rec { inherit x; y = x; }`, "n", `let n = 1; in rec { x = n; y = x; }`},
		{`x: let inherit |x; in x`, "n", `x: let n = x; in n`},
		{`|x: let inherit x; in x`, "n", `n: let x = n; in x`},
		{"let |x = 1; in {\n  inherit\n    a\n    x\n    b\n    ;\n}", "n", "let n = 1; in {\n  inherit\n    a\n    ;\n    x = n;\n    inherit\n    b\n    ;\n}"},
		// An inherit that defines the variable keeps the attribute it reads. The
		// parentheses tell it from a plain selection when renaming back.
		{`let inherit (s) |x; in x`, "n", `let n = (s).x; in n`},
		{`let inherit (s.t) a x b; in |x`, "n", `let inherit (s.t) a; n = (s.t).x; inherit (s.t) b; in n`},
		{`let inherit (f 1) |x; in x`, "n", `let n = ((f 1)).x; in n`},
		{`let |s = { }; in { inherit (s) a; }`, "n", `let n = { }; in { inherit (n) a; }`},
		// A binding that would name itself becomes an inherit.
		{`x: let |n = x; in n`, "x", `x: let inherit x; in x`},
		{`|n: let x = n; in x`, "x", `x: let inherit x; in x`},
		{`|n: { inherit a; x = n; inherit b; }`, "x", `x: { inherit a x b; }`},
		{"|n: {\n  inherit a;\n  x = n;\n  inherit b;\n}", "x", "x: {\n  inherit a;\n  inherit x;\n  inherit b;\n}"},
		{`let |n = (s).x; in n`, "x", `let inherit (s) x; in x`},
		{`let |n = s.x; in n`, "x", `let x = s.x; in x`},
		// Quotes stay as they were.
		{`let "|x" = 1; in x`, "n", `let "n" = 1; in n`},
		{`let ${"|x"} = 1; in x`, "n", `let ${"n"} = 1; in n`},
		{`let "|foo bar" = 1; in { inherit "foo bar"; }`, "n", `let "n" = 1; in { "foo bar" = n; }`},
		{`let "|n" = 1; in { "foo bar" = n; }`, "foo bar", `let "foo bar" = 1; in { inherit "foo bar"; }`},
		{`let inherit (s) |"foo bar"; in 1`, "n", `let "n" = (s)."foo bar"; in 1`},
		{`|x: x`, "foo-bar'", `foo-bar': foo-bar'`},
		// Attributes of rec, when every reader is in sight.
		{`let s = rec { |x = 1; y = x; }; in s.x + s.y`, "n", `let s = rec { n = 1; y = n; }; in s.n + s.y`},
		{`let s = rec { |x.a = 1; y = x; }; in { inherit (s) x y; z = s ? x.a; }`, "n",
			`let s = rec { n.a = 1; y = n; }; in { x = (s).n; inherit (s) y; z = s ? n.a; }`},
		{`(rec { |x = 1; y = x; }).y`, "n", `(rec { n = 1; y = n; }).y`},
		{`let f = a: rec { |x = a; }; in (f 1).x`, "n", `let f = a: rec { n = a; }; in (f 1).n`},
		// Arguments passed by name, when every call is in sight.
		{`let f = { |x, y ? x }: x + y; in f { x = 1; }`, "n", `let f = { n, y ? n }: n + y; in f { n = 1; }`},
		{`x: let f = { |x }: x; in f { inherit x; }`, "n", `x: let f = { n }: n; in f { n = x; }`},
		{`let f = a: { |x }: x; g = f 1; in [ (g { x = 2; }) (f 3 { x.a = 4; x.b = 5; }) ]`, "n",
			`let f = a: { n }: n; g = f 1; in [ (g { n = 2; }) (f 3 { n.a = 4; n.b = 5; }) ]`},
		{`let f = { |x, ... }@args: args.x + args.y; in { x = 1; y = 2; } |> f`, "n",
			`let f = { n, ... }@args: args.n + args.y; in { n = 1; y = 2; } |> f`},
		{`let f = { |x }: f { inherit x; }; in f { x = 1; }`, "n", `let f = { n }: f { inherit n; }; in f { n = 1; }`},
		{`let f = { |x, y }: x; in f rec { x = 1; y = x; }`, "n", `let f = { n, y }: n; in f rec { n = 1; y = n; }`},
		// A name of a Nix global is free when nothing uses the global.
		{`let |x = 1; in x`, "map", `let map = 1; in map`},
		// A syntax error elsewhere does not matter.
		{`{ a = |x: x; b = ; }`, "n", `{ a = n: n; b = ; }`},
		// Positions count UTF-16 units.
		{`let é = "𝄞é"; |x = 1; in "𝄞é${x}"`, "n", `let é = "𝄞é"; n = 1; in "𝄞é${n}"`},
	} {
		src, at := cut(t, tt.src)
		if strings.Contains(src, "é =") {
			src, tt.want = strings.ReplaceAll(src, "é =", "e ="), strings.ReplaceAll(tt.want, "é =", "e =")
			at--
		}
		got, err := renameAt(t, src, at, tt.to)
		if err != nil {
			t.Errorf("%s to %s: %v", tt.src, tt.to, err)
		} else if got != tt.want {
			t.Errorf("%s to %s:\n got %s\nwant %s", tt.src, tt.to, got, tt.want)
		}
	}
}

func TestRefuse(t *testing.T) {
	for _, tt := range []struct{ src, to, why string }{
		// The new name.
		{`let |x = 1; in x`, "", "not a valid"},
		{`let |x = 1; in x`, "1a", "not a valid"},
		{`let |x = 1; in x`, "a b", "not a valid"},
		{`let |x = 1; in x`, "in", "keyword"},
		{`let |x = 1; in x`, "or", "keyword"},
		{`let "|x" = 1; in x`, "a b", "not a valid"},
		{`let |x = 1; in x - 1`, "__sub", "Nix itself"},
		// Capture and shadowing.
		{`let |x = 1; n = 2; in x`, "n", "already"},
		{`{ |x, n }: x`, "n", "already"},
		{`{ x }@|n: x`, "x", "already"},
		{`let |x = 1; in (n: x)`, "n", "another"},
		{`n: let |x = 1; in n`, "n", "another"},
		{`let |x = 1; in with s; n`, "n", "another"},
		{`let |x = 1; in map`, "map", "another"},
		{`let |x = 1; in let n = 2; inherit x; in 3`, "n", "another"},
		{`n: { inherit ({ a = |x: { inherit n; }; }) a; }`, "n", "another"},
		{`x: let |n = (x); in n`, "x", "another"},
		{`x: let |n /* c */ = x; in n`, "x", "another"},
		// Not a variable of this file.
		{`with s; |x`, "n", "with"},
		{`|map (a: a)`, "n", "built into Nix"},
		{`|zzz`, "n", "not defined"},
		{`{ |x = 1; }`, "n", "attribute"},
		{`{ inherit (s) |x; }`, "n", "attribute"},
		// Readers and callers that cannot be followed.
		{`rec { |x = 1; }`, "n", "attribute"},
		{`mk rec { |x = 1; }`, "n", "line 1"},
		{`let s = rec { |x = 1; }; in with s; x`, "n", "line 1"},
		{`let s = rec { |x = 1; }; in s.${a}`, "n", "line 1"},
		{`let s = rec { |x = 1; }; in s.n or 2`, "n", "line 1"},
		{`let s = rec { |x = 1; __overrides = { }; }; in s.x`, "n", "__overrides"},
		{`let { x = 1; |body = x; }`, "n", "body"},
		{`{ f = { |x }: x; }`, "n", "callers"},
		{`let f = { |x }: x; in map f [ ]`, "n", "line 1"},
		{`let f = { |x }: x; in f args`, "n", "line 1"},
		{`let f = { |x, ... }: x; in f { x = 1; n = 2; }`, "n", "line 1"},
		{`let f = { |x }: x; in f { ${a} = 1; }`, "n", "line 1"},
		{`let f = { |x }@args: g args; in f { x = 1; }`, "n", "line 1"},
		{`let f = { |x }: x; in (if a then f else g) { x = 1; }`, "n", "line 1"},
		// The old name cannot be written as a variable.
		{`let inherit "|a b"; in 1`, "n", "quote"},
		// Syntax errors around the name.
		{`let |x = 1; y = ; in x`, "n", "syntax error"},
		{`let |x = 1; in [ x`, "n", "syntax error"},
	} {
		src, at := cut(t, tt.src)
		got, err := renameAt(t, src, at, tt.to)
		if err == nil {
			t.Errorf("%s to %q: got %s, want a refusal", tt.src, tt.to, got)
		} else if !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s to %q: refused with %q, want it to mention %q", tt.src, tt.to, err, tt.why)
		}
	}
}

func TestNothingToRename(t *testing.T) {
	for _, marked := range []string{`let| x = 1; in x`, `{ a = 1; |}`, `s.a|`, `"te|xt"`, `|`} {
		src, at := cut(t, marked)
		tree, file := analyze(t, src)
		if symbol, err := Prepare(tree, file, tree.PositionAt(at)); symbol != nil || err != nil {
			t.Errorf("%s: got %v, %v", marked, symbol, err)
		}
	}
}

func TestSelectionRanges(t *testing.T) {
	for _, tt := range []struct {
		src  string
		want []string
	}{
		{`let a = f (x + |yy); in a`, []string{"yy", "x + yy", "(x + yy)", "f (x + yy)", "a = f (x + yy);", "let a = f (x + yy); in a"}},
		{`{ a.b|c = "é ${x}"; }`, []string{"bc", "a.bc", `a.bc = "é ${x}";`, `{ a.bc = "é ${x}"; }`}},
		{`{ a = "é ${x|}"; }`, []string{"x", "${x}", `"é ${x}"`, `a = "é ${x}";`, `{ a = "é ${x}"; }`}},
		{`{ a = |; b = 1; }`, nil},
		{`|`, nil},
	} {
		src, at := cut(t, tt.src)
		tree, _ := analyze(t, src)
		var got []string
		for _, r := range SelectionRanges(tree, tree.PositionAt(at)) {
			got = append(got, src[tree.OffsetAt(r.Start):tree.OffsetAt(r.End)])
		}
		if tt.want != nil && !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %q, want %q", tt.src, got, tt.want)
		}
		for i := range got {
			if i > 0 && (len(got[i]) <= len(got[i-1]) || !strings.Contains(got[i], got[i-1])) {
				t.Errorf("%s: %q does not grow to %q", tt.src, got[i-1], got[i])
			}
		}
	}
}
