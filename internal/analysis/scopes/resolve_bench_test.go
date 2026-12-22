package scopes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// BenchmarkResolve references every name of one large let at doubling sizes:
// ns/op should about double with them. A fourfold step means resolving a name
// scans its scope again.
func BenchmarkResolve(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000} {
		var src strings.Builder
		src.WriteString("let\n")
		for i := range n {
			fmt.Fprintf(&src, "  a%d = %d;\n", i, i)
		}
		src.WriteString("in [\n")
		for i := range n {
			fmt.Fprintf(&src, "  a%d\n", i)
		}
		src.WriteString("]\n")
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
