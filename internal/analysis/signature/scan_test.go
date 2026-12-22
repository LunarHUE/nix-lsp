package signature

import (
	"fmt"
	"strings"
	"testing"
)

// at splits a source at its `¦` mark, which stands for the cursor.
func at(t testing.TB, marked string) (src []byte, offset int) {
	t.Helper()
	offset = strings.Index(marked, "¦")
	if offset < 0 {
		t.Fatalf("no mark in %q", marked)
	}
	return []byte(strings.Replace(marked, "¦", "", 1)), offset
}

// describeCall writes a call as `f a #1`, with the current argument last.
func describeCall(src []byte, c Call) string {
	text := string(src[c.Func.Start:c.Func.End])
	for _, arg := range c.Args {
		text += " " + string(src[arg.Start:arg.End])
	}
	text += fmt.Sprintf(" #%d", len(c.Args))
	if s := c.Set; s != nil {
		text += " {" + s.Attr
		if s.Naming {
			text += "|" + string(src[s.Word.Start:s.Word.End]) + "|" + strings.Join(s.Names, ",")
		}
		text += "}"
		if s.Lambda {
			text += " lambda"
		}
	}
	return text
}

func TestCallsAt(t *testing.T) {
	tests := []struct{ src, want string }{
		{"f ¦", "f #0"},
		{"f¦", ""},
		{"f¦ a", ""},
		{"f a¦", "f #0"},
		{"f a ¦", "f a #1"},
		{"f a ¦ b", "f a #1"},
		{"f a¦b c", "f #0"},
		{"f a b¦", "f a #1"},
		{"lib.strings.join ¦", "lib.strings.join #0"},
		{"f a.b.c ¦", "f a.b.c #1"},
		{"f a.¦", "f #0"},
		{"f a.b or c ¦", "f a.b or c #1"},
		{"f a.${x} ¦", "f a.${x} #1"},
		{`f a."b c" ¦`, `f a."b c" #1`},
		{`f "a b" ¦`, `f "a b" #1`},
		{`f "a ¦"`, "f #0"},
		{`f "a ${g ¦}"`, "g #0; f #0"},
		{"f ''a ¦''", ""},
		{"f ./a ¦", "f ./a #1"},
		{"f ./¦", "f #0"},
		{"f ../¦", "f #0"},
		{"f ./a/${x}/b ¦", "f ./a/${x}/b #1"},
		{"f [ a ] ¦", "f [ a ] #1"},
		{"f [ a ¦ ]", "f #0"},
		{"[ f ¦ ]", ""},
		{"[ (f ¦) ]", "f #0"},
		{"f (g ¦)", "g #0; f #0"},
		{"f (g a) ¦", "f (g a) #1"},
		{"f (g a)¦", "f #0"},
		{"(f a) ¦", "(f a) #0"},
		{"(import ./x.nix) ¦", "(import ./x.nix) #0"},
		{"import ./x.nix ¦", "import ./x.nix #1"},
		{"f { a = 1; } ¦", "f { a = 1; } #1"},
		{"f rec { a = 1; } ¦", "f rec { a = 1; } #1"},
		{"f (x: g x ¦)", "g x #1; f #0"},
		{"f (let a = 1; in g ¦)", "g #0; f #0"},
		{"f (let a = g ¦; in 1)", "g #0; f #0"},

		// Operators and keywords end an application.
		{"f a + ¦", ""},
		{"f a + g ¦", "g #0"},
		{"f a // ¦", ""},
		{"f a; ¦", ""},
		{"f -¦", ""},
		{"f a == ¦", ""},
		{"if f a then g ¦", "g #0"},
		{"if f ¦", "f #0"},
		{"with f; g ¦", "g #0"},
		{"assert f a; g ¦", "g #0"},
		{"x: f ¦", "f #0"},
		{"a |> f ¦", "f #0"},
		{"let a = f 1; in g ¦", "g #0"},
		{"let a = f ¦", "f #0"},
		{"{ a = let b = 1; in b; c = f ¦", "f #0"},
		{"{ a = f ¦; }", "f #0"},
		{"{ f ¦ }", ""},
		{"{ inherit (f) a ¦; }", ""},
		// The ';' is missing before `b`.
		{"{ a = f 1\n  b = g ¦", "g #0"},

		{"# f ¦", ""},
		{"f /* a ¦ */", ""},
		{"f # a\n ¦", "f #0"},

		// Sets.
		{"f {¦", "f #0 {||}"},
		{"f { ¦ }", "f #0 {||}"},
		{"f { a¦ }", "f #0 {a|a|}"},
		{"f { a¦b }", "f #0 {a|ab|}"},
		{"f { a = ¦", "f #0 {a}"},
		{"f { a = 1; ¦", "f #0 {||a}"},
		{"f { a = 1; ¦ b = 2; inherit c; inherit (d) e; }", "f #0 {||a,b,c,e}"},
		{"f { inherit a; ¦ }", "f #0 {||a}"},
		{"f { a.b = ¦", "f #0 {a}"},
		{"f { a.¦", "f #0 {a}"},
		{"f { a ¦", "f #0 {a}"},
		{"f { a = { b = ¦", "f #0 {a}"},
		{"f { a = [ ¦", "f #0 {a}"},
		{"f { a = g ¦", "g #0; f #0 {a}"},
		{"f { a = g { b = ¦", "g #0 {b}; f #0 {a}"},
		{"f { inherit a¦; }", "f #0 {a}"},
		{`f { "a" = ¦`, "f #0 {a}"},
		{"f x { a = 1; } { b = ¦", "f x { a = 1; } #2 {b}"},
		{"f ({ a = ¦", "f #0 {a}"},
		{"f (x // { a = ¦", "f #0 {a}"},
		{"f (with x; { a = ¦", "f #0 {a}"},
		{"f (if c then { a = ¦", "f #0 {a}"},
		{"f (let b = 1; in { a = ¦", "f #0 {a}"},
		{"f (self: { a = ¦", "f #0 {a} lambda"},
		{"f (self: rec { ¦ }", "f #0 {||} lambda"},
		// The set belongs to g, or to neither.
		{"f (g { a = ¦", "g #0 {a}; f #0"},
		{"f (g x { a = ¦", "g x #1 {a}; f #0"},
		{"f [ { a = ¦", "f #0"},
		{"f { a, ¦", "f #0 {}"},
	}
	for _, tc := range tests {
		src, offset := at(t, tc.src)
		var got []string
		for _, call := range CallsAt(src, offset) {
			got = append(got, describeCall(src, call))
		}
		if got := strings.Join(got, "; "); got != tc.want {
			t.Errorf("%s\n got %s\nwant %s", tc.src, got, tc.want)
		}
	}
}
