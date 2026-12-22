package links

import (
	"fmt"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestLinks(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want         []string // "path ..." or "url ..."
	}{
		{"paths", `[ ./a.nix ../b /etc/c ~/d ./. ]`, []string{"path ./a.nix", "path ../b", "path /etc/c", "path ~/d", "path ./."}},
		{"built paths", `[ ./x/${b}/c.nix ./a${c} ~/${d} <nixpkgs> <nixpkgs/lib> ]`, nil},
		{"a path inside a string's interpolation", `"a ${./b.nix} c"`, []string{"path ./b.nix"}},
		{"the text of a path in a string", `"./b.nix"`, nil},
		{"strings", `{ url = "https://a.example/b?c=d#e"; }`, []string{"url https://a.example/b?c=d#e"}},
		{"unquoted", `{ url = http://a.example/b; }`, []string{"url http://a.example/b"}},
		{"other schemes", `{ a = "github:a/b"; b = "git+https://a.example/b"; c = "ftp://a.example"; d = github:a/b; }`, nil},
		{"prose", `"See https://a.example/b, (https://c.example/d) or <https://e.example/>."`,
			[]string{"url https://a.example/b", "url https://c.example/d", "url https://e.example/"}},
		{"balanced brackets", `"https://a.example/B_(c)"`, []string{"url https://a.example/B_(c)"}},
		{"ends at an escape", `"https://a.example/b\nnext"`, []string{"url https://a.example/b"}},
		{"runs into an interpolation", `"https://a.example/${b}/c"`, nil},
		{"runs into a dollar", "''https://a.example/''${b} https://b.example/$c''", nil},
		{"interpolation later on", `"https://a.example/b ${c}"`, []string{"url https://a.example/b"}},
		{"no host", `"https:// http://${a} https://."`, nil},
		{"indented", "''\n  # é https://a.example/b\n  curl http://c.example\n''", []string{"url https://a.example/b", "url http://c.example"}},
		{"comments", "# https://a.example/b ./c\n1", nil},
		{"broken file", `{ a = ./b.nix; c = ; d = "https://a.example"`, []string{"path ./b.nix", "url https://a.example"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := syntax.Parse([]byte(test.source))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, link := range Links(tree) {
				kind, text := "path", link.Path
				if link.URL != "" {
					kind, text = "url", link.URL
				}
				got = append(got, fmt.Sprintf("%s %s", kind, text))
				covered := test.source[tree.OffsetAt(link.Range.Start):tree.OffsetAt(link.Range.End)]
				if covered != text {
					t.Errorf("the range of %q covers %q", text, covered)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
