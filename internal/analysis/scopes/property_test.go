package scopes

import (
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

// TestCutFileKeepsPath cuts valid files inside every attribute path. The option
// path at the cut must be the one the whole file gives, although nothing after
// the cursor is there to close the open braces.
func TestCutFileKeepsPath(t *testing.T) {
	checked := 0
	for _, sample := range syntaxtest.Samples(t) {
		whole := parse(t, string(sample.Src))
		whole.Walk(func(n syntax.Node) bool {
			if n.Kind() != "binding" {
				return true
			}
			attrpath := n.ChildByFieldName("attrpath")
			for i, segment := range attrpath.NamedChildren() {
				if i == 0 || segment.Kind() != "identifier" {
					continue
				}
				want, wantOK := assembleBindingPath(n, attrpath, i-1)
				if len(want) > 0 && want[0] == "config" {
					want = want[1:]
				}
				cut := parse(t, string(sample.Src[:segment.StartByte()+1]))
				got, ok := CompletionContextAt(Analyze(cut), cut, cut.PositionAt(segment.StartByte()+1))
				if ok != wantOK || ok && (got.Kind != OptionPath || !pathsEqual(got.Prefix, want)) {
					t.Errorf("%s:%d: got %v %q %v, want %q %v", sample.Name, segment.Range().Start.Line+1, got.Kind, got.Prefix, ok, want, wantOK)
				}
				checked++
			}
			return true
		})
	}
	if checked < 40 {
		t.Errorf("checked only %d cursors", checked)
	}
}
