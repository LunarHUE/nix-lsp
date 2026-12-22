package syntax

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	sitter "github.com/smacker/go-tree-sitter"
)

// navigationSources covers narrow and wide nodes, comments, missing tokens and
// error recovery, each also cut off at every eighth of its length.
func navigationSources() []string {
	whole := []string{
		"",
		"{ config, lib, ... }@args: let inherit (lib) mkIf; a.b = 1; in rec { x = a: a + 1; y = ''s ${x} ''; }",
		"with (import ./x.nix { }); if a then [ 1 ./b ] else a.b or c",
		"{\n" + strings.Repeat("  # note\n  a = [ 1 2 ];\n", 40) + "}",
		"{\n" + strings.Repeat("  # note\n", 100) + "}",
		"[ " + strings.Repeat("a /* é */ (b) ", 60) + "]",
		"{ a = " + strings.Repeat(") ; ", 50) + "}",
		strings.Repeat("{a=", 40),
		"{ x = ;\n" + strings.Repeat("  y = 1\n", 30) + "}",
	}
	var all []string
	for _, source := range whole {
		for eighth := 1; eighth <= 8; eighth++ {
			all = append(all, source[:len(source)*eighth/8])
		}
	}
	return all
}

func parseNavigation(t *testing.T, source string) *Tree {
	t.Helper()
	tree, err := Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// treeSitterRoot parses source with the go-tree-sitter package.
func treeSitterRoot(t *testing.T, source string) *sitter.Node {
	t.Helper()
	parser := sitter.NewParser()
	parser.SetLanguage(sitter.NewLanguage(nixLanguage()))
	tree, err := parser.ParseCtx(context.Background(), nil, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return tree.RootNode()
}

// everyNode calls fn for every node of tree, anonymous ones included.
func everyNode(tree *Tree, fn func(Node)) {
	var visit func(Node)
	visit = func(node Node) {
		fn(node)
		for _, child := range node.children(false) {
			visit(child)
		}
	}
	visit(tree.Root())
}

// TestTreeMatchesTreeSitter compares every node, field and child list with the
// tree the go-tree-sitter package builds from the same source.
func TestTreeMatchesTreeSitter(t *testing.T) {
	// The fields "element" and "binding" are left out. Inside an ERROR node a cursor
	// reports them and the lookup by name does not.
	fields := []string{"attrpath", "expression", "body", "function", "argument", "formals", "universal", "name", "default", "ellipses",
		"attrs", "attr", "attrset", "environment", "condition", "consequence", "alternative", "left", "right", "operator"}
	for _, source := range navigationSources() {
		same := func(got Node, want *sitter.Node) bool {
			if want == nil || got.IsZero() {
				return want == nil && got.IsZero()
			}
			return got.Kind() == want.Type() && got.StartByte() == int(want.StartByte()) && got.EndByte() == int(want.EndByte()) &&
				got.isNamed() == want.IsNamed() && got.IsMissing() == want.IsMissing() && got.HasError() == want.HasError()
		}
		var compare func(got Node, want *sitter.Node)
		compare = func(got Node, want *sitter.Node) {
			if !same(got, want) {
				t.Fatalf("%s at %d in %q: want %s at %d", got.Kind(), got.StartByte(), source, want.Type(), want.StartByte())
			}
			for _, field := range fields {
				if !same(got.ChildByFieldName(field), want.ChildByFieldName(field)) {
					t.Fatalf("%s at %d in %q: field %s differs", got.Kind(), got.StartByte(), source, field)
				}
			}
			all, named := got.children(false), got.children(true)
			if len(all) != int(want.ChildCount()) || len(named) != int(want.NamedChildCount()) {
				t.Fatalf("%s in %q: %d children and %d named, want %d and %d", got.Kind(), source,
					len(all), len(named), want.ChildCount(), want.NamedChildCount())
			}
			for i, child := range all {
				if child.Parent() != got {
					t.Fatalf("child %d of %s in %q has another parent", i, got.Kind(), source)
				}
				compare(child, want.Child(i))
			}
			for i, child := range named {
				if !same(child, want.NamedChild(i)) {
					t.Fatalf("%s in %q: named child %d differs", got.Kind(), source, i)
				}
			}
		}
		compare(parseNavigation(t, source).Root(), treeSitterRoot(t, source))
	}
}

// TestNodeOutlivesTree holds only a node while its tree is collected and the
// parser that built it goes on to parse other files.
func TestNodeOutlivesTree(t *testing.T) {
	var group sync.WaitGroup
	for range 8 {
		node := parseNavigation(t, "{ a = [ 1 2 ]; }").Root().NamedChildren()[0].NamedChildren()[0]
		group.Go(func() {
			for range 50 {
				parseNavigation(t, "{\n"+strings.Repeat("  b = x: y;\n", 40)+"}")
				runtime.GC()
				if got := node.NamedChildren()[0].Text(); got != "a = [ 1 2 ];" || node.Parent().Parent().Kind() != "source_code" {
					t.Errorf("node reads %q after its tree was dropped", got)
					return
				}
			}
		})
	}
	group.Wait()
}

// A cancellation must stop only its own parse, never the next one to use the
// same parser.
func TestCancelledParseDoesNotReachTheNext(t *testing.T) {
	long := []byte("{\n" + strings.Repeat("  a = [ 1 2 ];\n", 20000) + "}")
	want := len(parseNavigation(t, "{ a = 1; }").nodes)
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		go cancel()
		if tree, err := ParseCtx(ctx, long); err != nil && (tree != nil || ctx.Err() == nil) {
			t.Fatalf("tree %v, error %v", tree, err)
		}
		if got := len(parseNavigation(t, "{ a = 1; }").nodes); got != want {
			t.Fatalf("%d nodes after a cancelled parse, want %d", got, want)
		}
	}
}

// The indexed parent lookup of tree-sitter answers "binding" for this brace.
func TestMissingTokenParent(t *testing.T) {
	tree := parseNavigation(t, "{ a = 1;")
	parent := "no missing } in the tree"
	everyNode(tree, func(node Node) {
		if node.Kind() == "}" && node.IsMissing() {
			parent = node.Parent().Kind()
		}
	})
	if parent != "attrset_expression" {
		t.Fatalf("parent of the missing } = %q, want attrset_expression", parent)
	}
}

func TestChildrenTouching(t *testing.T) {
	for _, source := range navigationSources() {
		tree := parseNavigation(t, source)
		everyNode(tree, func(node Node) {
			for offset := -1; offset <= len(source)+1; offset += 1 + len(source)/64 {
				var want []Node
				for _, child := range node.children(true) {
					if child.StartByte() <= offset && offset <= child.EndByte() {
						want = append(want, child)
					}
				}
				got := node.ChildrenTouching(offset)
				if len(got) != len(want) {
					t.Fatalf("%s at %d in %q: %d children, want %d", node.Kind(), offset, source, len(got), len(want))
				}
				for i := range got {
					if got[i] != want[i] {
						t.Fatalf("%s at %d in %q: child %d differs", node.Kind(), offset, source, i)
					}
				}
			}
		})
	}
}

func TestZeroNodeNavigation(t *testing.T) {
	var zero Node
	if zero.NamedChildren() != nil || zero.ChildrenTouching(0) != nil || !zero.Parent().IsZero() || !zero.ChildByFieldName("name").IsZero() {
		t.Fatal("navigation from the zero Node found something")
	}
}

func TestConcurrentNavigation(t *testing.T) {
	tree := parseNavigation(t, "{\n"+strings.Repeat("  # note\n  a = [ 1 2 ];\n", 40)+"}")
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			tree.Walk(func(node Node) bool {
				node.ChildrenTouching(node.StartByte())
				node.ChildByFieldName("expression").Parent().Kind()
				return true
			})
		})
	}
	group.Wait()
}

// TestPiecesMatchWhole parses sets in small pieces and in one go. The odd ones
// hold text that looks like a cut and is not.
func TestPiecesMatchWhole(t *testing.T) {
	defer func(size int) { pieceSize = size }(pieceSize)
	pieceSize = 40
	binding := "  a.b = x: {\n    c = [ 1 ];\n  };\n\n  inherit (d) e;\n"
	odd := func(text string) string { return strings.Repeat(binding, 3) + text + strings.Repeat(binding, 3) }
	for name, test := range map[string]struct {
		source string
		split  bool
	}{
		"plain":           {"# top\n{\n  lib,\n}:\n\nself: {\n\n" + odd("") + "\n}\n# end\n", true},
		"operator":        {"let z = 1; in\nz // {\n" + odd("") + "} // z\n", true},
		"operator after":  {"{\n" + odd("") + "} // {\n  z = 1;\n}\n", false},
		"comments":        {"{\n  # first\n" + odd("  # note\n  z = 1; # why\n  # more\n") + "}\n", true},
		"indented string": {"{\n" + odd("  s = ''\n  t = 1;\n  u = 2;\n  v = 3;\n  w = 4;\n  x = 5;\n  '';\n") + "}\n", false},
		"block comment":   {"{\n" + odd("  /*\n  t = 1;\n  u = 2;\n  v = 3;\n  w = 4;\n  x = 5;\n  */\n") + "}\n", false},
		"with":            {"{\n" + odd("  s =\n  with aaaaaaaaaaaaa;\n  with bbbbbbbbbbbbbb;\n  with cccccccccccc;\n  z;\n") + "}\n", false},
		"closed early":    {"{\n" + odd("  z = 1; } // { y = 1;\n") + "}\n", false},
		"broken":          {"{\n" + odd("  z = ;\n") + "}\n", false},
		"rec":             {"rec {\n" + odd("") + "}\n", false},
	} {
		whole, err := parseWhole(context.Background(), []byte(test.source))
		if err != nil {
			t.Fatal(err)
		}
		pieces := parsePieces(context.Background(), []byte(test.source))
		if (pieces != nil) != test.split {
			t.Errorf("%s: parsed in pieces = %v, want %v", name, pieces != nil, test.split)
		}
		if pieces != nil && !slices.Equal(pieces, whole) {
			t.Errorf("%s: the pieces give another tree", name)
		}
	}
}
