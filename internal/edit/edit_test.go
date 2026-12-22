package edit

import (
	"context"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t *testing.T, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// first returns the first node of the given kind.
func first(tree *syntax.Tree, kind string) syntax.Node {
	var found syntax.Node
	tree.Walk(func(n syntax.Node) bool {
		if found.IsZero() && n.Kind() == kind {
			found = n
		}
		return found.IsZero()
	})
	return found
}

func TestDelete(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"own line", "{\n  a = 1;\n  b = 2;\n}", "{\n  b = 2;\n}"},
		{"CRLF", "{\r\n  a = 1;\r\n  b = 2;\r\n}", "{\r\n  b = 2;\r\n}"},
		{"shared line", "{ a = 1; b = 2; }", "{  b = 2; }"},
		{"trailing comment stays", "{\n  a = 1; # n\n}", "{\n   # n\n}"},
		{"several lines", "{\n  a = {\n    c = 1;\n  };\n}", "{\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, ok := first(parse(t, tc.src), "binding").EditTarget()
			if !ok {
				t.Fatal("no target")
			}
			edits, ok := Delete([]byte(tc.src), target)
			if !ok {
				t.Fatal("refused")
			}
			if got, _ := Apply([]byte(tc.src), edits); string(got) != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeleteRefuses(t *testing.T) {
	src := []byte("{ a = 1; }")
	target, ok := first(parse(t, string(src)), "binding").EditTarget()
	if !ok {
		t.Fatal("no target")
	}
	if _, ok := Delete(src); ok {
		t.Error("no targets accepted")
	}
	if _, ok := Delete(src, target, target); ok {
		t.Error("overlapping targets accepted")
	}
	if _, ok := Delete(src[:4], target); ok {
		t.Error("a target from another text accepted")
	}
	if _, ok := Delete(src, syntax.Target{}); ok {
		t.Error("the zero target accepted")
	}
}

func TestInsertFormal(t *testing.T) {
	for _, tc := range []struct{ src, name, want string }{
		{"{ a }: a", "b", "{ a, b }: a"},
		{"{ a, ... }: a", "b", "{ a, b, ... }: a"},
		{"{ a ? 1 # n\n}: a", "b", "{ a ? 1, b # n\n}: a"},
		{"{ a }: a", "a", ""},
		{"{ a }@b: a", "b", ""},
		{"{ a }: a", "with", ""},
		{"{ a }: a", "x.y", ""},
		{"{ a b }: a", "c", ""},
		{"{ }: 1", "a", ""},
	} {
		got := ""
		slot, _ := first(parse(t, tc.src), "formals").FormalSlot()
		if edits, ok := InsertFormal(slot, tc.name); ok {
			out, _ := Apply([]byte(tc.src), edits)
			got = string(out)
		}
		if got != tc.want {
			t.Errorf("%q plus %q: got %q, want %q", tc.src, tc.name, got, tc.want)
		}
	}
}

func TestApplyAndCheck(t *testing.T) {
	src := []byte("{ a = 1; }")
	if Check(context.Background(), []byte(`{ a = "x; b = y; }`), []Edit{{10, 11, "c"}}) {
		t.Error("Check allows an edit inside an unclosed string")
	}
	for _, tc := range []struct {
		name      string
		edits     []Edit
		want      string
		wantCheck bool
	}{
		{"unordered", []Edit{{6, 7, "2"}, {2, 3, "b"}}, "{ b = 2; }", true},
		{"adds an error", []Edit{{7, 8, ""}}, "{ a = 1 }", false},
		{"overlap", []Edit{{2, 5, ""}, {4, 7, ""}}, "", false},
		{"past the end", []Edit{{5, 99, ""}}, "", false},
		{"backwards", []Edit{{5, 4, ""}}, "", false},
		{"nothing", nil, "{ a = 1; }", false},
	} {
		if got, ok := Apply(src, tc.edits); string(got) != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: Apply = %q, %v", tc.name, got, ok)
		}
		if got := Check(context.Background(), src, tc.edits); got != tc.wantCheck {
			t.Errorf("%s: Check = %v", tc.name, got)
		}
	}
}
