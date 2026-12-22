package scopes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// BenchmarkAnalyze runs doubling sizes: ns/op should about double with them. A
// fourfold step means something rescans the file per node again.
func BenchmarkAnalyze(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000} {
		var src strings.Builder
		src.WriteString("{\n")
		for i := range n {
			fmt.Fprintf(&src, "  a%d = { x = %d; y = [ 1 2 ]; };\n", i, i)
		}
		src.WriteString("}\n")
		tree, err := syntax.Parse([]byte(src.String()))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				Analyze(tree)
			}
		})
	}
}
