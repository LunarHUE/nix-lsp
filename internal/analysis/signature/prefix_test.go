package signature

import (
	"context"
	"testing"
)

// realCalls are typed one byte at a time, between the text before and after.
var realCalls = []struct {
	before, call, after string
	// want is the part to highlight for each byte of call that matters: the offset
	// where a stretch starts, and the label from there on.
	want []stretch
}{
	{"{ lib }:\nlet\n  f = { a, b ? 1, c }: rest: a;\nin\n{\n  x = ", `f { a = [ 1 2 ]; b = "x y ${toString 3}"; c.d = { e = 1; }; } (g 1)`, ";\n  y = { z = 1; };\n}\n", []stretch{
		{" {", "f <{ a, b ? 1, c }> rest"},
		{" =", "f { <a>, b ? 1, c } rest"},
		{" b", "f <{ a, b ? 1, c }> rest"},
		{" =", "f { a, <b ? 1>, c } rest"},
		{" c", "f <{ a, b ? 1, c }> rest"},
		{".d", "f { a, b ? 1, <c> } rest"},
		{" } (g", "f <{ a, b ? 1, c }> rest"},
		{" (g", "f { a, b ? 1, c } <rest>"},
	}},
	{"{ lib, pkgs }:\n{\n  text = ", `lib.join ", " (map (x: "${x}/bin") [ pkgs.a pkgs.b ])`, ";\n  other = 1;\n}\n", []stretch{
		{` ",`, "lib.join <sep> list"},
		{" (map", "lib.join sep <list>"},
	}},
	{"{ stdenv, fetchurl }:\n", "stdenv.mkDerivation (self: {\n  pname = \"a\";\n  src = fetchurl { url = ./x/y; };\n  z = 1;\n})", "\n", []stretch{
		{" (self", "stdenv.mkDerivation <{ pname, src, ... }>"},
		{" =", "stdenv.mkDerivation { <pname>, src, ... }"},
		{"\n  src", "stdenv.mkDerivation <{ pname, src, ... }>"},
		{" = fetchurl", "stdenv.mkDerivation { pname, <src>, ... }"},
		{"\n  z", "stdenv.mkDerivation <{ pname, src, ... }>"},
	}},
}

type stretch struct{ from, label string }

// TestEveryPrefix types real calls one byte at a time, with the rest of the file
// both present and missing. Help must always be there and point at the right
// argument.
func TestEveryPrefix(t *testing.T) {
	for _, call := range realCalls {
		start := 0
		var marks []int
		for _, s := range call.want {
			i := indexFrom(call.call, s.from, start)
			if i < 0 {
				t.Fatalf("no %q in %q", s.from, call.call)
			}
			marks = append(marks, i)
			start = i + 1
		}
		for n := 1; n <= len(call.call); n++ {
			want := ""
			for i, mark := range marks {
				if n > mark {
					want = call.want[i].label
				}
			}
			for _, after := range []string{call.after, "", call.call[n:] + call.after} {
				src := call.before + call.call[:n] + after
				tree, file := parse(t, src)
				h, ok := At(context.Background(), tree, file, len(call.before)+n, testSources(t, nil))
				if want == "" {
					if ok {
						t.Errorf("%q: got %s, want nothing", src[len(call.before):], describeHelp(h))
					}
					continue
				}
				if !ok {
					t.Errorf("nothing at %q", call.call[:n]+"¦"+after)
					continue
				}
				// An inner call or a name that is still being typed is fine.
				if got := describeHelp(h); got != want && h.Function.Name == firstWord(want) && !naming(h) {
					t.Errorf("%q:\n got %s\nwant %s", call.call[:n]+"¦"+after, got, want)
				}
			}
		}
	}
}

func naming(h Help) bool { return h.Set != nil && h.Set.Naming }

func firstWord(s string) string {
	for i := range s {
		if s[i] == ' ' {
			return s[:i]
		}
	}
	return s
}

func indexFrom(s, sub string, from int) int {
	for i := from; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
