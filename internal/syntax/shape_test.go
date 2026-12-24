package syntax

import (
	"reflect"
	"testing"
)

func TestBodyAndUnwrap(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"plain", "{ a = 1; }", "{ a = 1; }"},
		{"leading comments", "# one\n/* two */ { a = 1; }", "{ a = 1; }"},
		{"parens", "((1))", "1"},
		{"comment in parens", "( # c\n 1)", "1"},
		{"let", "let a = 1; in a", "a"},
		{"with", "with lib; [ ]", "[ ]"},
		{"assert", "assert true; [ ]", "[ ]"},
		{"nested", "with lib; (let a = 1; in assert a; { })", "{ }"},
		{"function stays", "(x: x)", "x: x"},
		{"legacy let stays", "let { body = 1; }", "let { body = 1; }"},
		{"empty", "", ""},
		{"only a comment", "# c", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, err := Parse([]byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			if got := Unwrap(tree.Body()).Text(); got != tt.want {
				t.Fatalf("Unwrap(Body()) = %q, want %q", got, tt.want)
			}
		})
	}
	var none *Tree
	if !Unwrap(none.Body()).IsZero() {
		t.Fatal("nil tree has a body")
	}
}

func TestStaticPath(t *testing.T) {
	tests := []struct {
		path string
		want []string
	}{
		{"a", []string{"a"}},
		{"a.b.c", []string{"a", "b", "c"}},
		{`a."b.c"`, []string{"a", "b.c"}},
		{`""`, []string{""}},
		{"a.${b}", nil},
		{`a."x${b}"`, nil},
	}
	for _, tt := range tests {
		tree, err := Parse([]byte("{ " + tt.path + " = 1; }"))
		if err != nil {
			t.Fatal(err)
		}
		var attrpath Node
		tree.Walk(func(n Node) bool {
			if n.Kind() == "attrpath" {
				attrpath = n
			}
			return true
		})
		got, ok := StaticPath(attrpath)
		if ok != (tt.want != nil) || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("StaticPath(%s) = %q, %v, want %q", tt.path, got, ok, tt.want)
		}
	}
	if _, ok := StaticPath(Node{}); ok {
		t.Error("StaticPath of a zero node is ok")
	}
}

func TestSelections(t *testing.T) {
	tree, err := Parse([]byte("[ (a.override { }) p.${n}.override (b.override or c) override a.override.x a.overrideAttrs ]"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range tree.Selections("override") {
		got = append(got, n.Text())
	}
	if want := []string{"a.override", "p.${n}.override", "b.override or c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Selections = %q, want %q", got, want)
	}
}
