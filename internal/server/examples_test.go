package server

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
)

func TestColorable(t *testing.T) {
	block := func(language, code string) string {
		return "Text.\n\n```" + language + "\n" + code + "\n```\n\nMore => text."
	}
	for _, tc := range []struct{ name, doc, want string }{
		{"no block", "a => b", "a => b"},
		{"valid", block("nix", "f 1"), block("nix", "f 1")},
		{"valid without a language", block("", "f 1"), block("nix", "f 1")},
		{"result", block("nix", "f 1\n=> [ 1 ]"), block("nix", "f 1\n# => [ 1 ]")},
		{"indented result", block("nix", "f 1\n  => 1"), block("nix", "f 1\n  # => 1")},
		{"result on the same line", block("nix", "f 1 => 1"), block("nix", "f 1 # => 1")},
		{"long result", block("nix", "f 1\n=> {\n  a = 1;\n}\ng 2\n=> 3"), block("nix", "f 1\n# => {\n  # a = 1;\n# }\ng 2\n# => 3")},
		{"result on the next line", block("nix", "f 1\n=>\n[ 1 ]"), block("nix", "f 1\n# =>\n# [ 1 ]")},
		{"result in words", block("nix", "f 1\n=> error: no\n   such [file\n\ng 2"), block("nix", "f 1\n# => error: no\n   # such [file\n\ng 2")},
		{"two examples", block("nix", "f 1\n=> 1\n\ng 2\n=> 2"), block("nix", "f 1\n# => 1\n\ng 2\n# => 2")},
		{"type", block("", "f :: a -> b"), block("text", "f :: a -> b")},
		{"not Nix", block("nix", "nix-repl> 1 +"), block("text", "nix-repl> 1 +")},
		{"another language", block("console", "$ f => 1"), block("console", "$ f => 1")},
		{"arrow in a string", block("nix", `f "a => b"`), block("nix", `f "a => b"`)},
		{"in a list", "- ```nix\n  f 1\n  => 1\n  ```", "- ```nix\n  f 1\n  # => 1\n  ```"},
		{"more marks", "````nix\nf 1\n=> 1\n````", "````nix\nf 1\n# => 1\n````"},
		{"never closed", "```nix\nf 1\n=> 1", "```nix\nf 1\n# => 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := colorable(tc.doc); got != tc.want {
				t.Errorf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestLibraryHoverHasOnlyNixInNixBlocks(t *testing.T) {
	got := libMarkdown(dialect.Dialect{}, []string{"mapAttrsToList"})
	for _, want := range []string{"```text\nmapAttrsToList ::", "# => [ \"xa\" \"yb\" ]"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}
