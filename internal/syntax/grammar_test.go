package syntax

import (
	"strings"
	"testing"
)

// grammar_test.go pins what the vendored grammar adds to upstream. See
// third_party/tree-sitter-nix/VENDORED.md.

func TestPipeOperators(t *testing.T) {
	tests := []struct{ src, want string }{
		{"a |> b", "(a |> b)"},
		{"a <| b", "(a <| b)"},
		{"a |> b |> c", "((a |> b) |> c)"},
		{"a <| b <| c", "(a <| (b <| c))"},
		// Every other operator binds tighter.
		{"a -> b |> c || d", "((a -> b) |> (c || d))"},
		{"f x |> g y", "(f x |> g y)"},
		// Lix binds `|>` tighter than `<|`. Nix has no rule for the mix.
		{"a |> b <| c", "((a |> b) <| c)"},
		{"a <| b |> c", "(a <| (b |> c))"},
		{"a <| b |> c <| d", "(a <| ((b |> c) <| d))"},
		{"a |> b <| c |> d", "((a |> b) <| (c |> d))"},
	}
	for _, tt := range tests {
		tree := mustParse(t, tt.src)
		if diags := tree.Diagnostics(); len(diags) != 0 {
			t.Errorf("%s: diagnostics = %v", tt.src, diags)
			continue
		}
		if got := groups(tree.Body()); got != tt.want {
			t.Errorf("%s groups as %s, want %s", tt.src, got, tt.want)
		}
	}
}

// groups spells an expression with every operator in parentheses.
func groups(n Node) string {
	if n.Kind() != "binary_expression" {
		return n.Text()
	}
	return "(" + groups(n.ChildByFieldName("left")) + " " +
		n.ChildByFieldName("operator").Text() + " " +
		groups(n.ChildByFieldName("right")) + ")"
}

func TestPipeBodies(t *testing.T) {
	for _, src := range []string{
		"x: x |> f",
		"let a = 1; in a |> f",
		"with a; b |> f",
		"assert a; b |> f",
		"if a then b else c |> f",
		"{ a = b |> f; }",
		"[ (a |> f) ]",
		`"${a |> f}"`,
		"a |> (x: x)",
		"a |>f",
		"a<|b",
		"a\n  |> f\n  # note\n  |> g",
	} {
		if diags := mustParse(t, src).Diagnostics(); len(diags) != 0 {
			t.Errorf("%s: diagnostics = %v", src, diags)
		}
	}
	// A lambda, let or if operand needs parentheses in Nix and in Lix. `if` is not
	// covered here, because a condition can end the operand.
	for _, src := range []string{"a |> x: x", "a |>", "|> a", "a |> let b = 1; in b"} {
		if len(mustParse(t, src).Diagnostics()) == 0 {
			t.Errorf("%s: no diagnostic", src)
		}
	}
}

func TestSyntaxNixAccepts(t *testing.T) {
	for _, src := range []string{
		"~/${x}",
		"~/${x}/b",
		"~/a${x}",
		"~/a/${x}.nix",
		"{ inherit; }",
		"let inherit; in 1",
		"{ inherit (a); }",
		"let { body = 1; }",
		"__curPos",
		"https://example.org/a?b=c",
		"{ or = 1; }.or",
		"x: x.or or 1",
		"[ (x: x) or ]",
		"{\r\n  a = 1;\r\n  b = ''\r\n    c\r\n  '';\r\n}\r\n",
		".5 + 1.e3",
		"[ # a\r1 ] # b\r\n",
	} {
		if diags := mustParse(t, src).Diagnostics(); len(diags) != 0 {
			t.Errorf("%s: diagnostics = %v", strings.ReplaceAll(src, "\r", `\r`), diags)
		}
	}
}

func TestApplication(t *testing.T) {
	tests := []struct{ src, function, argument string }{
		{"f x", "f", "x"},
		{"x |> f", "f", "x"},
		{"f <| x", "f", "x"},
		{"x |> f |> g", "g", "x |> f"},
		{"a + b", "", ""},
		{"f", "", ""},
	}
	for _, tt := range tests {
		function, argument, ok := Application(mustParse(t, tt.src).Body())
		if function.Text() != tt.function || argument.Text() != tt.argument || ok != (tt.function != "") {
			t.Errorf("%s applies %q to %q (%v)", tt.src, function.Text(), argument.Text(), ok)
		}
	}
}

// TestLexNewSyntax: the token reader and the grammar must agree on pipes, home
// paths and empty inherits.
func TestLexNewSyntax(t *testing.T) {
	for src, want := range map[string]string{
		"a |> b":       "a |> b",
		"a # c\r|> b":  "a # c |> b",
		"a <| b":       "a <| b",
		"a||b|>c":      "a || b |> c",
		"<a> <| <b>":   "<a> <| <b>",
		"~/${x}/b":     "~/ ${ x } /b",
		"{ inherit; }": "{ inherit ; }",
	} {
		var got []string
		for _, tok := range Lex([]byte(src)) {
			got = append(got, src[tok.Start:tok.End])
		}
		if joined := strings.Join(got, " "); joined != want {
			t.Errorf("%s reads as %q, want %q", src, joined, want)
		}
	}
}

func TestRepairNewSyntax(t *testing.T) {
	for _, src := range []string{
		"{ a = x |> f\n  b = 1; }",
		"{ a = f <| x\n  b = 1; }",
		"{ a = ~/${x}\n  b = 1; }",
	} {
		if res := repaired(t, src); res.Status != RepairClean || len(res.Inserted) != 1 {
			t.Errorf("%q: status %v, inserted %v", src, res.Status, res.Inserted)
		}
	}
}
