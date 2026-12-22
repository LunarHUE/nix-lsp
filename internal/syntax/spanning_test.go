package syntax

import (
	"strings"
	"testing"
)

func TestExpressionSpanning(t *testing.T) {
	for _, tc := range []struct{ src, text, want string }{
		{"f a b", "f", "variable_expression"},
		{"f a b", "f a", "apply_expression"},
		{"f a b", "f a b", "apply_expression"},
		{"f a b", "a b", ""},
		{"f a b", " a", ""},
		{"(f a).b c", "(f a)", "parenthesized_expression"},
		{"(f a).b c", "(f a).b", "select_expression"},
		{"[ ./a.nix ]", "./a.nix", "path_expression"},
		{"{ x y", "x", ""},
	} {
		tree, err := Parse([]byte(tc.src))
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(tc.src, tc.text)
		got := ""
		if node := tree.ExpressionSpanning(start, start+len(tc.text)); !node.IsZero() {
			got = node.Kind()
		}
		if got != tc.want {
			t.Errorf("%q in %q: got %q, want %q", tc.text, tc.src, got, tc.want)
		}
	}
}
