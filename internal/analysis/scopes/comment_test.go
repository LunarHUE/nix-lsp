package scopes

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The cursor descents must still see comments, which NamedChildren leaves out:
// without them the cursor below looks like it sits in an empty submodule.
func TestNoCompletionInsideComment(t *testing.T) {
	src := "{ networking.wireguard = { /* note  here */ }; }"
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	inside := posAtByte(src, strings.Index(src, " here"))
	if got, ok := CompletionContextAt(Analyze(tree), tree, inside); ok {
		t.Errorf("completion inside a comment = %+v, want none", got)
	}
	after := posAtByte(src, strings.Index(src, "*/")+3)
	if got, ok := CompletionContextAt(Analyze(tree), tree, after); !ok || got.Kind != OptionPath {
		t.Errorf("completion beside a comment = %+v, %v, want option names", got, ok)
	}
}
