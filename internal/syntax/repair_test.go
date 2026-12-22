package syntax

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// sexp returns the tree-sitter S-expression of src, used to pin the raw recovery
// shape a broken input parses to BEFORE asserting how the fixer rewrites it. If a
// grammar bump reshapes recovery, the pinned string changes and the test flags it
// before the fixer's assumptions silently rot.
func sexp(t *testing.T, src string) string {
	t.Helper()
	tree, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return tree.tree.RootNode().String()
}

// repairCase pins, for one broken input, both its raw recovery S-expression and
// the source the fixer must produce.
type repairCase struct {
	name      string
	src       string
	wantSexp  string
	wantFixed string
}

var repairCases = []repairCase{
	{
		name:      "simple-unterminated-binding",
		src:       "{ x = 1 }",
		wantSexp:  `(source_code expression: (attrset_expression (binding_set binding: (binding attrpath: (attrpath attr: (identifier)) expression: (integer_expression) (MISSING ";")))))`,
		wantFixed: "{ x = 1; }",
	},
	{
		name:      "nested-attrset-missing-inner-semicolon",
		src:       "{ config, ... }:\n{\n  networking.wireguard.interfaces = {\n    wg0 = {\n      \n    }\n  };\n}\n",
		wantSexp:  `(source_code expression: (function_expression formals: (formals formal: (formal name: (identifier)) ellipses: (ellipses)) body: (attrset_expression (binding_set binding: (binding attrpath: (attrpath attr: (identifier) attr: (identifier) attr: (identifier)) expression: (attrset_expression (binding_set binding: (binding attrpath: (attrpath attr: (identifier)) expression: (attrset_expression) (MISSING ";")))))))))`,
		wantFixed: "{ config, ... }:\n{\n  networking.wireguard.interfaces = {\n    wg0 = {\n      \n    };\n  };\n}\n",
	},
	{
		name:      "swallowed-following-binding",
		src:       "{ a = 1\n  b = 2; }",
		wantSexp:  `(source_code expression: (attrset_expression (binding_set binding: (binding attrpath: (attrpath attr: (identifier)) expression: (apply_expression function: (apply_expression function: (integer_expression) argument: (variable_expression name: (identifier))) (ERROR) argument: (integer_expression))))))`,
		wantFixed: "{ a = 1;\n  b = 2; }",
	},
}

func TestRepairFixesMissingSemicolon(t *testing.T) {
	for _, tc := range repairCases {
		t.Run(tc.name, func(t *testing.T) {
			// Pin the raw recovery shape first (dump-before-code).
			if got := sexp(t, tc.src); got != tc.wantSexp {
				t.Fatalf("recovery S-expression drifted:\n got: %s\nwant: %s", got, tc.wantSexp)
			}

			res := repaired(t, tc.src)
			if res.Status == RepairUntouched {
				t.Fatalf("Status = untouched for %q", tc.src)
			}
			// (a) the repaired tree has no errors.
			if res.Tree.Root().HasError() {
				t.Errorf("repaired tree still has errors\nsexp: %s", res.Tree.tree.RootNode().String())
			}
			// (b) the repaired source equals the expected fixed source.
			if got := string(res.Tree.Content()); got != tc.wantFixed {
				t.Errorf("repaired source = %q, want %q", got, tc.wantFixed)
			}
			// (e) repair changed nothing but inserted ";" bytes.
			assertOnlySemicolonInsertions(t, tc.src, string(res.Tree.Content()))
		})
	}
}

func TestRepairCleanInputIsUntouched(t *testing.T) {
	src := "{ x = 1; y = 2; }"
	res := repaired(t, src)
	if res.Status != RepairUntouched {
		t.Errorf("Status = repaired for clean input")
	}
	if len(res.Inserted) != 0 {
		t.Errorf("Inserted = %v, want none for clean input", res.Inserted)
	}
	if got := string(res.Tree.Content()); got != src {
		t.Errorf("content = %q, want unchanged %q", got, src)
	}
	if res.Tree.Root().HasError() {
		t.Errorf("clean input reported as having errors")
	}
}

func TestRepairUnrepairableInputKeepsOriginal(t *testing.T) {
	// A lone attribute / unterminated string the missing-';' fixer does not touch:
	// it must return the ORIGINAL tree with an untouched status, never invent an edit.
	for _, src := range []string{
		`{ "unterminated`,
		`{ name }`,
		`{ x = { y = 1 } }`, // whole-attrset ERROR blob, not a missing-';' shape
	} {
		res := repaired(t, src)
		if res.Status != RepairUntouched {
			t.Errorf("Status = repaired for unrepairable %q", src)
		}
		if len(res.Inserted) != 0 {
			t.Errorf("Inserted = %v for unrepairable %q, want none", res.Inserted, src)
		}
		if got := string(res.Tree.Content()); got != src {
			t.Errorf("content = %q, want original %q", got, src)
		}
		if !res.Tree.Root().HasError() {
			t.Errorf("original tree for %q lost its error", src)
		}
	}
}

func TestRepairMultipleSemicolonsAndMapping(t *testing.T) {
	// Two missing ';' in a row: the loop fixes both, and the edit list maps a
	// position past both insertions correctly (nontrivial mapping case (c)).
	src := "{ x = 1\n  y = 2\n  z = 3; }"
	res := repaired(t, src)
	if res.Status == RepairUntouched {
		t.Fatal("Status = untouched")
	}
	if res.Tree.Root().HasError() {
		t.Fatalf("repaired tree still has errors\nsexp: %s", res.Tree.tree.RootNode().String())
	}
	want := "{ x = 1;\n  y = 2;\n  z = 3; }"
	if got := string(res.Tree.Content()); got != want {
		t.Fatalf("repaired source = %q, want %q", got, want)
	}
	if len(res.Inserted) != 2 {
		t.Fatalf("Inserted = %v, want 2 insertions", res.Inserted)
	}
	assertOnlySemicolonInsertions(t, src, string(res.Tree.Content()))

	// Each ';' shifts what follows it by one. The end of a value stays before the
	// ';' inserted there.
	index := textpos.NewIndex([]byte(src))
	for _, tc := range []struct{ off, want int }{
		{0, 0},
		{strings.Index(src, "1") + 1, strings.Index(want, "1") + 1},
		{strings.Index(src, "2") + 1, strings.Index(want, "2") + 1},
		{strings.Index(src, "3") + 1, strings.Index(want, "3") + 1},
	} {
		if got := res.Tree.OffsetAt(res.MapPosition(index.PositionAt(tc.off))); got != tc.want {
			t.Errorf("offset %d maps to %d, want %d", tc.off, got, tc.want)
		}
	}
}

// assertOnlySemicolonInsertions verifies fixed is original with only ";" bytes
// inserted: deleting every ";" that is not already accounted for must recover the
// original. It checks the invariant directly by walking both strings and allowing
// the fixed side to get ahead only on ';' characters.
func assertOnlySemicolonInsertions(t *testing.T, original, fixed string) {
	t.Helper()
	oi := 0
	for fi := 0; fi < len(fixed); fi++ {
		if oi < len(original) && fixed[fi] == original[oi] {
			oi++
			continue
		}
		if fixed[fi] == ';' {
			continue // an inserted semicolon
		}
		t.Fatalf("repair changed a non-';' byte at fixed[%d]=%q; original=%q fixed=%q", fi, fixed[fi], original, fixed)
	}
	if oi != len(original) {
		t.Fatalf("repair dropped original bytes (consumed %d of %d); original=%q fixed=%q", oi, len(original), original, fixed)
	}
}
