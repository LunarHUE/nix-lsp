package server

import (
	"fmt"
	"os"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// withSources adds where the name at pos comes from to hover, which may be nil.
func withSources(hover *Hover, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	sources := file.NameSources(pos)
	if len(sources) == 0 {
		return hover
	}
	text := scopes.SourcesMarkdown(sources, func(r syntax.Range) string {
		// A new file that is not saved yet has nothing to open.
		if info, err := os.Stat(doc.path); err != nil || !info.Mode().IsRegular() {
			return ""
		}
		return fmt.Sprintf("%s#L%d", doc.uri, r.Start.Line+1)
	})
	if hover != nil {
		hover.Contents.Value += "\n\n" + text
		return hover
	}
	if ref := file.ReferenceAt(pos); ref != nil {
		return wrapValueHover(text, ref.Range)
	}
	return nil
}
