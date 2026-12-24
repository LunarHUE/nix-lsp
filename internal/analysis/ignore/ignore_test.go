package ignore

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t testing.TB, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// at returns a diagnostic on the first occurrence of name.
func at(t testing.TB, tree *syntax.Tree, name, code string) syntax.Diagnostic {
	t.Helper()
	i := strings.Index(string(tree.Content()), name)
	if i < 0 {
		t.Fatalf("no %q in source", name)
	}
	return syntax.Diagnostic{Code: code, Range: syntax.Range{Start: tree.PositionAt(i), End: tree.PositionAt(i + len(name))}}
}

const unused = "unused-binding"

// TestFilter puts an unused-binding, an unknown-package and a syntax error on
// each of the names AA, BB and CC, and lists what is left of the first two.
func TestFilter(t *testing.T) {
	const all = "AA:u AA:p BB:u BB:p CC:u CC:p"
	tests := []struct{ name, src, want string }{
		{"no comment", "{\nAA = 1;\nBB = 1;\nCC = 1; }", all},
		{"end of line", "{\nAA = 1;\nBB = 1; # nixls: ignore\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"own line", "{\nAA = 1;\n# nixls: ignore\nBB = 1;\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"one code", "{\nAA = 1;\nBB = 1; # nixls: ignore unused-binding\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"two codes", "{\nAA = 1;\nBB = 1; # nixls: ignore unused-binding, unknown-package\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"no spaces", "{\nAA = 1;\nBB = 1; #nixls:ignore unknown-package,unused-binding\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"reason", "{\nAA = 1;\nBB = 1; # nixls: ignore unused-binding -- used by unknown-package\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"reason without codes", "{\nAA = 1;\nBB = 1; # nixls: ignore -- why\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"unknown code", "{\nAA = 1;\nBB = 1; # nixls: ignore typo\nCC = 1; }", all},
		{"unknown word", "{\nAA = 1;\nBB = 1; # nixls: ignored\nCC = 1; }", all},
		{"mentioned in prose", "{\nAA = 1;\nBB = 1; # see nixls: ignore\nCC = 1; }", all},
		{"blank lines and comments between", "{\nAA = 1;\n# nixls: ignore\n\n# why\n/* and\nwhy */\nBB = 1;\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"stacked", "{\nAA = 1;\n# nixls: ignore unused-binding\n# nixls: ignore unknown-package\nBB = 1;\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"above and behind", "{\nAA = 1;\n# nixls: ignore unused-binding\nBB = 1; # nixls: ignore unknown-package\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"block", "{\nAA = 1;\n/* nixls: ignore unused-binding */\nBB = 1; /* nixls: ignore unknown-package*/\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"block before code", "{\nAA = 1;\n/* nixls: ignore */ BB = 1;\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"block over two lines", "{\nAA = 1;\n/* nixls: ignore\n*/\nBB = 1;\nCC = 1; }", all},
		{"string", "{\nAA = 1;\nBB = \"# nixls: ignore\";\nCC = 1; }", all},
		{"multi-line string", "{\nAA = ''\n# nixls: ignore\n'';\nBB = 1;\nCC = 1; }", all},
		{"after a multi-line string", "{\nAA = ''\n''; BB = 1; # nixls: ignore\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"inside an interpolation", "{\nAA = 1; x = ''\n${\n# nixls: ignore\nBB}\n''; CC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"CRLF", "{\r\nAA = 1;\r\n# nixls: ignore\r\nBB = 1;\r\nCC = 1; }", "AA:u AA:p CC:u CC:p"},
		{"end of file", "{\nAA = 1;\nBB = 1;\nCC = 1; }\n# nixls: ignore", all},

		{"file", "# nixls: ignore-file\n{\nAA = 1;\nBB = 1;\nCC = 1; }", ""},
		{"file, one code", "# hello\n\n/* nixls: ignore-file unused-binding */\n{\nAA = 1;\nBB = 1;\nCC = 1; }", "AA:p BB:p CC:p"},
		{"file, below code", "{\n# nixls: ignore-file\nAA = 1;\nBB = 1;\nCC = 1; }", all},
		{"file, on the first line of code", "/* nixls: ignore-file */ {\nAA = 1;\nBB = 1;\nCC = 1; }", all},

		{"deadnix", "{\nAA = 1;\n# deadnix: skip\nBB = 1;\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"deadnix with a reason", "{\nAA = 1;\n# kept for x, deadnix: skip\nBB = 1;\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"deadnix behind code is about the next line", "{\nAA = 1; # deadnix: skip\nBB = 1;\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"deadnix before code", "{\nAA = 1;\n/* deadnix: skip */ BB = 1;\n\nCC = 1; }", "AA:u AA:p BB:p CC:u CC:p"},
		{"deadnix, comment between", "{\nAA = 1;\n# deadnix: skip\n# why\nBB = 1;\nCC = 1; }", all},
		{"deadnix, blank line between", "{\nAA = 1;\n# deadnix: skip\n\nBB = 1;\nCC = 1; }", all},
	}
	short := map[string]string{unused: "u", "unknown-package": "p"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree := parse(t, tt.src)
			var in []syntax.Diagnostic
			for _, name := range []string{"AA", "BB", "CC"} {
				for _, code := range []string{unused, "unknown-package", CodeSyntaxError, CodeMissingSyntax, ""} {
					d := at(t, tree, name, code)
					d.Message = name
					in = append(in, d)
				}
			}
			before := slices.Clone(in)
			var left []string
			never := 0
			for _, d := range Parse(tree).Filter(in) {
				if short[d.Code] == "" {
					never++
					continue
				}
				left = append(left, d.Message+":"+short[d.Code])
			}
			if got := strings.Join(left, " "); got != tt.want {
				t.Errorf("left %q, want %q", got, tt.want)
			}
			if never != 9 {
				t.Errorf("%d syntax errors left, want 9", never)
			}
			if !slices.Equal(in, before) {
				t.Error("Filter changed its input")
			}
		})
	}
}

func TestParseIsZeroWithoutComments(t *testing.T) {
	for _, src := range []string{"", "{ a = 1; } # ignore"} {
		if r := Parse(parse(t, src)); r.file != nil || r.lines != nil || r.named != nil {
			t.Errorf("Parse(%q) = %+v", src, r)
		}
	}
	Parse(nil).Filter(nil)
}

func TestUnknown(t *testing.T) {
	known := []string{unused, "unknown-package", "unused-input"}
	tests := []struct{ src, at, message string }{
		{"{ } # nixls: ignore", "", ""},
		{"{ } # nixls: ignore unused-binding", "", ""},
		{"{ } # deadnix: skip", "", ""},
		{"{ } # nixls: ignore SC2086", "", ""},
		{"{ } # nixls: ignore SC20", "SC20", `unknown diagnostic code "SC20"`},
		{"{ } # nixls: ignore unused-bindng", "unused-bindng", `unknown diagnostic code "unused-bindng"; did you mean "unused-binding"?`},
		{"{ } /* nixls: ignore unused-binding,é*/", "é", `unknown diagnostic code "é"`},
		{"# nixls: ignore-file nonsense\n{ }", "nonsense", `unknown diagnostic code "nonsense"`},
	}
	for _, tt := range tests {
		tree := parse(t, tt.src)
		got := Parse(tree).Unknown(known)
		if tt.message == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v, want none", tt.src, got)
			}
			continue
		}
		want := at(t, tree, tt.at, CodeUnknownIgnore)
		want.Message, want.Severity = tt.message, syntax.SeverityWarning
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s:\ngot  %+v\nwant %+v", tt.src, got, want)
		}
	}
}

func TestInsert(t *testing.T) {
	const comment = "# nixls: ignore unused-binding"
	// The diagnostic is on XX. An empty want means Insert refuses.
	tests := []struct{ name, src, want string }{
		{"own line", "let\n  XX = 1;\nin 1", "let\n  " + comment + "\n  XX = 1;\nin 1"},
		{"tabs", "let\n\t\tXX = 1;\nin 1", "let\n\t\t" + comment + "\n\t\tXX = 1;\nin 1"},
		{"first line", "let XX = 1; in 1", comment + "\nlet XX = 1; in 1"},
		{"CRLF", "let\r\n  XX = 1;\r\nin 1", "let\r\n  " + comment + "\r\n  XX = 1;\r\nin 1"},
		{"CRLF, first line", "let XX = 1;\r\nin 1", comment + "\r\nlet XX = 1;\r\nin 1"},
		{"below a plain comment", "let\n  # why\n  XX = 1;\nin 1", "let\n  # why\n  " + comment + "\n  XX = 1;\nin 1"},
		{"above a doc comment", "let\n  /** Doc.\n  */\n  XX = 1;\nin 1", "let\n  " + comment + "\n  /** Doc.\n  */\n  XX = 1;\nin 1"},
		{"doc comment behind code", "let a = 1; /** Doc. */\n  XX = 1;\nin a", ""},

		{"extend above", "let\n  # nixls: ignore foo\n  XX = 1;\nin 1", "let\n  # nixls: ignore foo, unused-binding\n  XX = 1;\nin 1"},
		{"extend behind", "let\n  XX = 1; # nixls: ignore a, b \nin 1", "let\n  XX = 1; # nixls: ignore a, b, unused-binding \nin 1"},
		{"extend a block", "let\n  XX = 1; /* nixls: ignore a */\nin 1", "let\n  XX = 1; /* nixls: ignore a, unused-binding */\nin 1"},
		{"not the comment of another line", "let\n  a = 1; # nixls: ignore a\n  XX = 1;\nin a", "let\n  a = 1; # nixls: ignore a\n  " + comment + "\n  XX = 1;\nin a"},
		{"not the file comment", "# nixls: ignore-file a\nlet XX = 1; in 1", "# nixls: ignore-file a\n" + comment + "\nlet XX = 1; in 1"},

		{"silenced already", "let\n  # nixls: ignore\n  XX = 1;\nin 1", ""},
		{"inside a string", "''\n  ${let XX = 1; in 1}\n''", ""},
		{"interpolation at the start of the line", "''\n${let XX = 1; in 1}\n''", ""},
		{"string ends on the line", "let a = ''\n  b\n''; XX = 1; in a", ""},
		{"string ends at the start of the line", "let a = ''\n''; XX = 1; in a", ""},
		{"code inside an interpolation", "''\n  ${\n  let XX = 1; in 1}\n''", "''\n  ${\n  " + comment + "\n  let XX = 1; in 1}\n''"},
		{"block comment ends on the line", "let /* a\n  b */ XX = 1; in 1", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree := parse(t, tt.src)
			edits, ok := Insert(tree, at(t, tree, "XX", unused))
			if !ok {
				if tt.want != "" {
					t.Error("refused")
				}
				return
			}
			got, _ := edit.Apply(tree.Content(), edits)
			if string(got) != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			after := parse(t, string(got))
			if left := Parse(after).Filter([]syntax.Diagnostic{at(t, after, "XX", unused)}); len(left) != 0 {
				t.Error("the new comment does not silence the diagnostic")
			}
		})
	}
}

func TestInsertKeepsDeadnix(t *testing.T) {
	tree := parse(t, "let\n  # deadnix: skip\n  XX = 1;\nin 1")
	edits, _ := Insert(tree, at(t, tree, "XX", "other"))
	got, _ := edit.Apply(tree.Content(), edits)
	if want := "let\n  # nixls: ignore other\n  # deadnix: skip\n  XX = 1;\nin 1"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, code := range []string{"", CodeSyntaxError, CodeMissingSyntax} {
		if _, ok := Insert(tree, at(t, tree, "XX", code)); ok {
			t.Errorf("Insert accepted code %q", code)
		}
	}
}

func TestReason(t *testing.T) {
	tree := parse(t, "{\n# nixls: ignore unused-binding -- not a code\nAA = 1; }")
	if got := Parse(tree).Unknown([]string{unused}); len(got) > 0 {
		t.Errorf("a reason counts as codes: %v", got)
	}
	edits, ok := Insert(tree, at(t, tree, "AA", "other"))
	if !ok || len(edits) != 1 || edits[0].Text != ", other" || !strings.HasPrefix(string(tree.Content()[edits[0].Start:]), " -- not") {
		t.Errorf("the code goes to the wrong place: %+v, %v", edits, ok)
	}
}
