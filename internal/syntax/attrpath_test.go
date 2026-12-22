package syntax

import (
	"slices"
	"strings"
	"testing"
)

func mustParse(t testing.TB, src string) *Tree {
	t.Helper()
	tree, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse(%q) error = %v", src, err)
	}
	return tree
}

// firstOfKind returns the first node of the given kind in depth-first order.
func firstOfKind(tree *Tree, kind string) Node {
	var found Node
	tree.Walk(func(n Node) bool {
		if found.IsZero() && n.Kind() == kind {
			found = n
		}
		return found.IsZero()
	})
	return found
}

func TestNamedChildrenSkipComments(t *testing.T) {
	tree := mustParse(t, "# header\n{ a /*x*/ . /*y*/ b = 1; }")
	if got := tree.Root().NamedChildren()[0].Kind(); got != "attrset_expression" {
		t.Errorf("first child of the file = %q, want attrset_expression", got)
	}
	if got := tree.Root().NamedChildrenWithComments()[0].Kind(); got != "comment" {
		t.Errorf("first unfiltered child of the file = %q, want comment", got)
	}
	if got := len(firstOfKind(tree, "attrpath").NamedChildren()); got != 2 {
		t.Errorf("attrpath has %d children, want 2", got)
	}
	if firstOfKind(tree, "comment").IsZero() {
		t.Error("Walk no longer visits comments")
	}
}

func TestAttrPathStatic(t *testing.T) {
	tests := []struct {
		path string
		want []string // nil when some segment has no static name
	}{
		{`a`, []string{"a"}},
		{`a.b-c.d'`, []string{"a", "b-c", "d'"}},
		{`or`, []string{"or"}},
		{`a /*x*/ . /*y*/ b`, []string{"a", "b"}},
		{`"a"`, []string{"a"}},
		{`""`, []string{""}},
		{`a."b.c"`, []string{"a", "b.c"}},
		{`"a # b"`, []string{"a # b"}},
		{`"é"`, []string{"é"}},
		{`"a\"b\\c\n\r\t\q"`, []string{"a\"b\\c\n\r\tq"}},
		{`"\${x}"`, []string{"${x}"}},
		{`"$${x}"`, []string{"$${x}"}},
		{`"a$b"`, []string{"a$b"}},
		{`${"a"}`, []string{"a"}},
		{`${/*x*/ ( /*y*/ ("a"))}`, []string{"a"}},
		{`${''a''}`, []string{"a"}},
		{`${''  a ''}`, []string{"a "}},
		{`${''''}`, []string{""}},

		{`${a}`, nil},
		{`a.${b}.c`, nil},
		{`"a${b}"`, nil},
		{`"a${"b"}"`, nil},
		{`${"${"a"}"}`, nil},
		{`${"a" + "b"}`, nil},
		{`${''a${b}''}`, nil},
		{`${}`, nil},
		{`a..b`, nil},
		// Nix rewrites these; the decoder does not claim to know the result.
		{"\"a\r\nb\"", nil},
		{"${''\n  a\n''}", nil},
		{`${''  ''}`, nil},
		{`${''a''$b''}`, nil},
	}
	for _, tt := range tests {
		tree := mustParse(t, "{ "+tt.path+" = 1; }")
		got, ok := AttrPathOf(firstOfKind(tree, "attrpath")).Static()
		if ok != (tt.want != nil) || !slices.Equal(got, tt.want) {
			t.Errorf("%q: Static() = %q, %v, want %q", tt.path, got, ok, tt.want)
		}
	}
}

func TestAttrPathOf(t *testing.T) {
	tree := mustParse(t, `{ inherit (x) a /*c*/ "b" ${"c"}; }`)
	if got, ok := AttrPathOf(firstOfKind(tree, "inherited_attrs")).Static(); !ok || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("inherited names = %q, %v", got, ok)
	}
	if got, ok := AttrPathOf(firstOfKind(tree, "string_expression")).Static(); !ok || !slices.Equal(got, []string{"b"}) {
		t.Errorf("lone name = %q, %v, want one segment", got, ok)
	}
	if got := AttrPathOf(tree.Root()); got != nil {
		t.Errorf("AttrPathOf(file) = %v, want nil", got)
	}
	if got, ok := AttrPathOf(Node{}).Static(); ok {
		t.Errorf("empty path is static: %q", got)
	}
	if got, ok := (AttrName{}).Static(); ok {
		t.Errorf("zero name is static: %q", got)
	}
	missing := AttrPathOf(firstOfKind(mustParse(t, `{ inherit; }`), "inherited_attrs"))
	if got, ok := missing.Static(); ok {
		t.Errorf("name the parser invented is static: %q", got)
	}
}

func TestAttrPathIndexAt(t *testing.T) {
	src := `{ "é".bb . "c d" = 1; }`
	tree := mustParse(t, src)
	path := AttrPathOf(firstOfKind(tree, "attrpath"))
	for sub, want := range map[string]int{
		"{":     -1,
		"\"é":   0,
		".bb":   0, // the end of a name belongs to it
		"bb":    1,
		"b .":   1,
		". \"c": -1,
		"c d":   2,
		" = 1":  2,
		"1;":    -1,
	} {
		if got := path.IndexAt(tree.PositionAt(strings.Index(src, sub))); got != want {
			t.Errorf("IndexAt(before %q) = %d, want %d", sub, got, want)
		}
	}
	if got := AttrPath(nil).IndexAt(Position{}); got != -1 {
		t.Errorf("empty path IndexAt = %d, want -1", got)
	}
}

func TestEntries(t *testing.T) {
	kinds := func(src, kind string) string {
		var out []string
		for _, e := range firstOfKind(mustParse(t, src), kind).Entries() {
			out = append(out, e.Kind())
		}
		return strings.Join(out, " ")
	}
	tests := []struct{ src, kind, want string }{
		{`{ /*c*/ a = 1; inherit b; inherit (c) d; }`, "attrset_expression", "binding inherit inherit_from"},
		{`rec { a = 1; }`, "rec_attrset_expression", "binding"},
		{`let a = 1; in a`, "let_expression", "binding"},
		{`let { a = 1; body = a; }`, "let_attrset_expression", "binding binding"},
		{`{ }`, "attrset_expression", ""},
		{`{ a = 1; ??? }`, "attrset_expression", "binding"},
		{`[ { a = 1; } ]`, "list_expression", ""},
	}
	for _, tt := range tests {
		if got := kinds(tt.src, tt.kind); got != tt.want {
			t.Errorf("%s: entries = %q, want %q", tt.src, got, tt.want)
		}
	}
	if got := (Node{}).Entries(); got != nil {
		t.Errorf("zero node entries = %v", got)
	}
}
