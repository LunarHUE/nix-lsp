package syntax

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

func repaired(t *testing.T, src string) *RepairResult {
	t.Helper()
	tree, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Repair(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRepairBeforeComment(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"same line", "{ a = 1 # n\n  b = 2; }", "{ a = 1; # n\n  b = 2; }"},
		{"own line", "{ a = 1\n  # n\n  b = 2; }", "{ a = 1;\n  # n\n  b = 2; }"},
		{"block comment", "{ a = 1 /* n */ b = 2; }", "{ a = 1; /* n */ b = 2; }"},
		{"before brace", "{ a = 1 # n\n}", "{ a = 1; # n\n}"},
		{"before in", "let a = 1 # n\nin a", "let a = 1; # n\nin a"},
		{"CRLF", "{ a = 1 # n\r\n  b = 2; }", "{ a = 1; # n\r\n  b = 2; }"},
		{"after inherit", "{ inherit a # n\n  b.c = 2; }", "{ inherit a; # n\n  b.c = 2; }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := repaired(t, tc.src)
			if got := string(res.Tree.Content()); got != tc.want || res.Status != RepairClean {
				t.Fatalf("status %v, got %q, want %q", res.Status, got, tc.want)
			}
			diags := res.Diagnostics()
			if len(diags) != 1 || !strings.HasPrefix(diags[0].Message, "syntax error: missing ';'") {
				t.Fatalf("diagnostics = %+v, want one missing ';'", diags)
			}
			anchor := res.original.PositionAt(strings.Index(tc.want, ";"))
			if diags[0].Range.Start != anchor {
				t.Errorf("reported at %v, want %v, the end of the value", diags[0].Range.Start, anchor)
			}
		})
	}
}

func TestRepairRejects(t *testing.T) {
	for _, src := range []string{
		"if 1 = 1 then 2 else 3",
		"(f a = b)",
		"{ a = if x then y; b = 2; }",
		"{ a =\n  b = 2; }",
		"{ a = \"x\n  b = 2; }",
		"{ a = ''x\n  b = 2; }",
		"{ a = 1; /* x\n  b = 2 }",
	} {
		res := repaired(t, src)
		if res.Status != RepairUntouched || string(res.Tree.Content()) != src {
			t.Errorf("%q: status %v, repaired to %q", src, res.Status, res.Tree.Content())
		}
		diags := res.Diagnostics()
		if len(diags) == 0 {
			t.Errorf("%q: no diagnostic", src)
		}
		for _, d := range diags {
			if strings.Contains(d.Message, "missing ';'") {
				t.Errorf("%q: claims %q, but a ';' does not fix it", src, d.Message)
			}
		}
	}
}

func TestNoFalseAttributeHasNoValue(t *testing.T) {
	for _, src := range []string{
		"{ foo\n  b = 2; }",
		"{ a = 1; foo\n  b = 2; }",
		"{ pkgs lib }: 1",
		"{ foo. }",
	} {
		diags := repaired(t, src).Diagnostics()
		if len(diags) == 0 {
			t.Errorf("%q: no diagnostic", src)
		}
		for _, d := range diags {
			if strings.Contains(d.Message, "has no value") {
				t.Errorf("%q: %s", src, d.Message)
			}
		}
	}
}

func TestRepairCancelled(t *testing.T) {
	tree, err := Parse([]byte("{ a = 1 }"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Repair(ctx, tree); err == nil {
		t.Error("no error from a cancelled context")
	}
}

func TestRepairAttemptsCapped(t *testing.T) {
	// The open bracket keeps the file broken, so each ';' costs its own attempt.
	tree, err := Parse([]byte("{\n" + strings.Repeat("  a = 1\n", 40) + "  z = [ 1;\n}\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Repair(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Inserted) > maxRepairAttempts {
		t.Errorf("%d insertions with %d attempts", len(res.Inserted), maxRepairAttempts)
	}
}

func BenchmarkRepairMissingSemicolons(b *testing.B) {
	for _, bindings := range []int{50, 100, 200, 400, 800} {
		for _, bench := range []struct{ name, tail string }{{"repairable", ""}, {"stuck", "  z = [ 1;\n"}} {
			src := "{\n" + strings.Repeat("  services.foo.enable = lib.mkDefault true\n", bindings) + bench.tail + "}\n"
			tree, err := Parse([]byte(src))
			if err != nil {
				b.Fatal(err)
			}
			b.Run(bench.name+"/"+strconv.Itoa(bindings), func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					if _, err := Repair(context.Background(), tree); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
