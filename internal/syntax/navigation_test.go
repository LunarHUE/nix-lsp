package syntax

import (
	"strings"
	"sync"
	"testing"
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

func TestChildrenMatchIndexedFetch(t *testing.T) {
	for _, source := range navigationSources() {
		everyNode(parseNavigation(t, source), func(node Node) {
			all, named := node.children(false), node.children(true)
			if len(all) != int(node.node.ChildCount()) || len(named) != int(node.node.NamedChildCount()) {
				t.Fatalf("%s in %q: %d children and %d named, want %d and %d", node.Kind(), source,
					len(all), len(named), node.node.ChildCount(), node.node.NamedChildCount())
			}
			for i, child := range all {
				if child.node != node.node.Child(i) {
					t.Fatalf("%s in %q: child %d differs", node.Kind(), source, i)
				}
			}
			for i, child := range named {
				if child.node != node.node.NamedChild(i) {
					t.Fatalf("%s in %q: named child %d differs", node.Kind(), source, i)
				}
			}
		})
	}
}

// Tree-sitter's own parent lookup answers "binding" for this missing brace.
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

func TestParentMatchesTreeSitter(t *testing.T) {
	fields := []string{"attrpath", "expression", "body", "function", "argument", "formals", "universal", "name", "default", "attrs", "environment"}
	for _, source := range navigationSources() {
		everyNode(parseNavigation(t, source), func(node Node) {
			// For a zero-width node tree-sitter can answer with the left neighbour that
			// ends at the same byte, so only its answers for other nodes are a reference.
			if node.StartByte() == node.EndByte() {
				return
			}
			if got, want := node.Parent().node, node.node.Parent(); got != want {
				t.Fatalf("%s at %d in %q: parent differs from tree-sitter's", node.Kind(), node.StartByte(), source)
			}
			for _, field := range fields {
				child := node.ChildByFieldName(field)
				if child.StartByte() < child.EndByte() && child.Parent().node != child.node.Parent() {
					t.Fatalf("%s of %s in %q: wrong parent", field, node.Kind(), source)
				}
			}
		})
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
					if got[i].node != want[i].node {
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
