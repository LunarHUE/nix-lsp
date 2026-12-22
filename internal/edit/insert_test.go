package edit

import (
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestInsertBinding(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"own line", "{\n  a = 1;\n  b = 2;\n}", "{\n  a = 1;\n  n = 0;\n  b = 2;\n}"},
		{"tabs and CRLF", "{\r\n\ta = 1;\r\n}", "{\r\n\ta = 1;\r\n\tn = 0;\r\n}"},
		{"shared line", "{ a = 1; b = 2; }", "{ a = 1; n = 0; b = 2; }"},
		{"line starts with it", "{\n  a = 1; b = 2;\n}", "{\n  a = 1; n = 0; b = 2;\n}"},
		{"comment stays with it", "{\n  a = 1; # one\n}", "{\n  a = 1; # one\n  n = 0;\n}"},
		{"block comment", "{\n  a = 1; /* one\n */\n}", "{\n  a = 1; n = 0; /* one\n */\n}"},
		{"several lines", "{\n  a = {\n    c = 1;\n  };\n}", "{\n  a = {\n    c = 1;\n  };\n  n = 0;\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, ok := first(parse(t, tc.src), "binding").EditTarget()
			if !ok {
				t.Fatal("no target")
			}
			edits, ok := InsertBinding([]byte(tc.src), target, "n = 0;")
			if !ok {
				t.Fatal("refused")
			}
			if got, _ := Apply([]byte(tc.src), edits); string(got) != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if !Check(t.Context(), []byte(tc.src), edits) {
				t.Error("Check refuses the edit")
			}
		})
	}
	if _, ok := InsertBinding(nil, syntax.Target{}, "n = 0;"); ok {
		t.Error("accepted the zero target")
	}
}
