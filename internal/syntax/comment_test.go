package syntax

import "testing"

func TestCommentText(t *testing.T) {
	tests := []struct{ raw, want string }{
		{"# a b ", "a b"},
		{"## a", "a"},
		{"#", ""},
		{"/* a */", "a"},
		{"/** a */", "a"},
		{"/**/", ""},
		{"/***/", ""},
		{"/**\n    a\n\n      - b\n    c\n  */", "a\n\n  - b\nc"},
		{"/* a\n   b */", "a\nb"},
		{"/*\n * a\n *\n * b\n */", "a\n\nb"},
		{"/*\n  é\n\té\n*/", " é\né"},
	}
	for _, tc := range tests {
		if got := CommentText(tc.raw); got != tc.want {
			t.Errorf("CommentText(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
