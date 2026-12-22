package syntax_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestAround(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"{ a = 1; b = f ¦; c = 2; d = 3; }", "{ b = f ; }"},
		{"{ a = 1; b = f { ¦ c = 2; d = 3; }", "{ b = f { c = 2; }"},
		{"{ a = 1; b = lib.¦ c = 2; d = 3; }", "{ b = lib. c = 2; }"},
		{"{ a = { x = 1; y = ¦; z = 1; }; b = 2; }", "{ a = { y = ; }; }"},
		// These names are in scope at the cursor.
		{"let a = 1; b = ¦; c = 2; in { d = 1; }", "let a = 1; b = ; c = 2; in { d = 1; }"},
		{"rec { a = 1; b = ¦; c = 2; }", "rec { a = 1; b = ; c = 2; }"},
		{"let s = { a = 1; b = s.a ¦; c = 2; }; in s", "let s = { a = 1; b = s.a ; c = 2; }; in s"},
		{"{ lib }: let a = 1; in { b = 1; c = a ¦; d = 2; }", "{ lib }: let a = 1; in { c = a ; }"},
		{"{ a = 1; b = let x = 1; in x ¦; c = 2; }", "{ b = let x = 1; in x ; }"},
		// The ';' of a head does not end a binding.
		{"{ a = 1; b = with c; ¦; d = 1; }", "{ b = with c; ; }"},
		{"{ a = 1; b = with ¦ c; d; e = 1; }", "{ b = with c; d; }"},
		{"{ a = 1; b = with ¦; d; e = 1; }", "{ b = with ; d; }"},
		{"{ a = \"${x}\"; b = \"${f ¦}\"; c = ''}''; }", "{ b = \"${f }\"; }"},
		{"{ a.let = 1; b = ¦; c = 2; }", "{ b = ; }"},
		{"{ a = 1; ) b = ¦; } } c = 2; }", "{ ) b = ; } } c = 2; }"},
		{"¦", ""},
	} {
		offset := strings.Index(tc.source, "¦")
		source := strings.Replace(tc.source, "¦", "", 1)
		got := string(syntax.Around([]byte(source), offset))
		if text := strings.Join(strings.Fields(got), " "); text != strings.TrimSpace(tc.want) {
			t.Errorf("%s\n got %s\nwant %s", tc.source, text, tc.want)
		}
	}
}

func TestAroundKeepsPlaces(t *testing.T) {
	source := []byte("{\n  é = 1;\n  # note\n  b = f { x\n  c = \"é\";\n  d = 2;\n}\n")
	for offset := range len(source) + 1 {
		got := syntax.Around(source, offset)
		if len(got) != len(source) {
			t.Fatalf("at %d: %d bytes became %d", offset, len(source), len(got))
		}
		for i := range got {
			if got[i] != source[i] && (got[i] != ' ' || source[i] == '\n') {
				t.Fatalf("at %d: byte %d is %q", offset, i, got[i])
			}
		}
	}
	if !bytes.Contains(source, []byte("é = 1")) {
		t.Error("Around changed its input")
	}
}
