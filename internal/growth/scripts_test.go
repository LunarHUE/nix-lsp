package growth

import (
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flakeref"
)

// TestScripts is TestGrowth for the files that are not Nix code.
func TestScripts(t *testing.T) {
	if !counting(t, 2*time.Minute) {
		return
	}
	for _, script := range []struct{ name, before, line string }{
		{"a.sh", "", "nix build .#a# \"$x#\" && x#=$(cd sub && pwd)\n"},
		{"a.sh", "", "f#() { cd $1; nix run .#a#; }; f# x\n"},
		{"a.sh", "", "f#() { f#; cd; }; f#\n"},
		{"a.sh", "#", "$( "},
		{"a.sh", "#", "\n` "},
		{"a.sh", "#", "\n{ (a; "},
		{"a.sh", "#", "\n! "},
		{"a.sh", "", "bash -c \"nix build .#a#"},
		{"a.sh", "", "bash -c 'nix build .#a#'\n"},
		{"a.sh", "", "cat <<E#\n.#a#\n"},
		{"a.sh", "", "cat <<E\n.#a#\nE\n"},
		{"Makefile", "", "X# = $(X) .#a#\na#: a\n\tnix build .#a# $(X#)\n"},
		{"justfile", "", "x# := \".#a#\"\na#:\n  nix build .#a# {{x#}}\n"},
		{".github/workflows/a.yml", "jobs:\n  a:\n    steps:\n", "      - run: |\n          nix build .#a#\n"},
		{".github/workflows/a.yml", "#\n", "- a: ["},
		{"a.md", "", "`nix build .#a#` and `` ` .#b\n"},
		{"a.md", "", "```sh\nnix build .#a#\n"},
	} {
		run := func(n int) int64 {
			content := []byte(script.before + lines(n, script.line))
			before := steps.Load()
			flakeref.Read(script.name, content)
			return steps.Load() - before
		}
		small, large := run(size), run(2*size)
		if ratio := float64(large) / float64(max(small, fewSteps)); ratio > maxRatio {
			t.Errorf("%s with %q: %d steps became %d at twice the size", script.name, script.line, small, large)
		}
	}
}
