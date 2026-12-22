package symbols

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// check compares Scan with the tree. It returns false if Scan was not sure, or if
// src has a syntax error.
func check(t *testing.T, label string, src []byte) bool {
	t.Helper()
	ctx := context.Background()
	file := facts.NewFile(src)
	tree, err := file.Tree(ctx)
	if err != nil {
		t.Error(err)
		return false
	}
	var got []Symbol
	sure, err := Scan(ctx, src, func(s Symbol) { got = append(got, s) })
	if err != nil {
		t.Error(err)
		return false
	}
	if !sure || tree.Root().HasError() {
		return false
	}
	bindings, err := file.Scopes(ctx)
	if err != nil {
		t.Error(err)
		return false
	}
	line := func(name string, r syntax.Range, variable bool) string {
		return fmt.Sprintf("%06d:%05d-%d:%d %q %v", r.Start.Line, r.Start.Character, r.End.Line, r.End.Character, name, variable)
	}
	var found, want []string
	for _, s := range got {
		r := syntax.Range{Start: tree.PositionAt(s.Start), End: tree.PositionAt(s.End)}
		found = append(found, line(string(s.Name), r, s.Variable))
	}
	Of(bindings, func(name string, b *scopes.Binding) {
		want = append(want, line(name, b.NameRange, b.Kind == scopes.LetBinding))
	})
	slices.Sort(found)
	slices.Sort(want)
	if !slices.Equal(found, want) {
		t.Errorf("%s: Scan() and scopes differ\n only Scan: %v\nonly scopes: %v", label, minus(found, want), minus(want, found))
	}
	return true
}

// minus returns the first few of a that are not in b.
func minus(a, b []string) (rest []string) {
	for _, s := range a {
		if !slices.Contains(b, s) && len(rest) < 5 {
			rest = append(rest, s)
		}
	}
	return rest
}

func TestScanFindsWhatScopesFind(t *testing.T) {
	for _, src := range []string{
		`{ }`, `{ }: 1`, `{ a }: a`, `{ a, b ? { c = 1; }, ... }@args: { d = b; }`, `args@{ a ? 1 }: a`, `{ ... }: { x = 1; }`,
		`{ a = 1; b.c.d = 2; "q r" = 3; "a".b = 4; a . b = 5; }`,
		`rec { a = 1; inherit b; inherit (c) d; }`,
		`{ inherit a "b" c; inherit (d { e = 1; }) f; }`,
		`let a = 1; inherit b; c = { inherit d; }; in { e = a; }`,
		`let { body = 1; x = { y = 2; }; }`,
		`let in { a = 1; }`,
		`{ a = with b; { c = 1; }; d = assert e; with f; g; h = 1; }`,
		`{ a = let b = with c; d; in with b; e; f = 1; }`,
		`{ ${a} = { b = 1; }; "x${a}y".z = { c = 1; }; d.${a + "x"} = 1; }`,
		`{ a = "t ${ { b = 1; }.b } ''"; c = ''x ${ let d = 1; in d }''; }`,
		`{ a = [ { b = 1; } (c { d = 1; }) ]; e = if f then { g = 1; } else { h = 1; }; }`,
		`{ a = x: y: { z, ... }: { b = 1; }; c = ./x/${d}/y; e = <nixpkgs>; f = https://a.b/c; }`,
		"{ # c = 1;\n a /* b = 2; */ = /* ; */ 1; }", "{ \"é\" = 1; b = \"é\"; }",
		`{ a = b.c or { d = 1; }; e = b ? f; "" = 1; inherit ""; inherit (a) ""; }`,
		`{ a = b.${c}.d; e = b."f${ { g = 1; }.g }"; }`,
	} {
		if !check(t, src, []byte(src)) {
			t.Errorf("Scan(%s) is not sure, or the source is broken", src)
		}
	}
}

// Names that have to be decoded are left to the tree, and so is broken code.
func TestScanLeavesTheRest(t *testing.T) {
	for _, src := range []string{
		`{ inherit "a\"b"; }`, `{ ${"a"} = 1; }`, `{ inherit ${"a"}; }`, `{ ${("a")}.b = 1; }`, `{ "a\nb" = 1; }`,
		`{ a = 1;`, `{ a = ); }`, `{ a 1; }`, `in 1`, `let`, `}`, `;`, `{ a, b = 1; }`, `{ a = 1; b }`,
	} {
		sure, err := Scan(context.Background(), []byte(src), func(Symbol) {})
		if sure || err != nil {
			t.Errorf("Scan(%s) = %v, %v, want false", src, sure, err)
		}
	}
}

func TestScanStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Scan(ctx, []byte(`{ a = 1; }`), func(Symbol) {}); err != context.Canceled {
		t.Errorf("Scan() = %v, want context.Canceled", err)
	}
}

func FuzzScan(f *testing.F) {
	f.Add([]byte(`{ a.b = let c = 1; in with c; { inherit d; }; ${e} = 1; }`))
	f.Fuzz(func(t *testing.T, src []byte) { check(t, string(src), src) })
}
