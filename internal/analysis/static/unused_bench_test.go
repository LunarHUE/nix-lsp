package static

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// BenchmarkUnusedBindings reports every binding of one large let as unused at
// doubling sizes: ns/op should about double with them.
func BenchmarkUnusedBindings(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000} {
		var src strings.Builder
		src.WriteString("let\n")
		for i := range n {
			fmt.Fprintf(&src, "  a%d = %d;\n", i, i)
		}
		src.WriteString("in 1\n")
		tree, err := syntax.Parse([]byte(src.String()))
		if err != nil {
			b.Fatal(err)
		}
		file := scopes.Analyze(tree)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				if got := len(unusedBindingDiagnostics(file)); got != n {
					b.Fatalf("got %d diagnostics, want %d", got, n)
				}
			}
		})
	}
}
