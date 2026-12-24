package server

import (
	"fmt"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// pathHover answers a hover for a static path: where it leads, and
// whether the target is missing or invisible to the flake, by the same rules as
// the diagnostics. It returns nil when pos is not on one.
func (h *Handler) pathHover(doc *document, file *scopes.File, pos syntax.Position) *Hover {
	target, ok := h.pathAt(doc, file, pos)
	if !ok {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**\n", target.Literal)
	if target.ViaDefault {
		fmt.Fprintf(&b, "resolves to `%s` (directory import)\n", target.Path)
	} else {
		fmt.Fprintf(&b, "resolves to `%s`\n", target.Path)
	}
	switch {
	case target.Exists == imports.Missing:
		b.WriteString("target does not exist")
	case static.ShouldWarnUntracked(doc.state, target):
		b.WriteString("exists but is not git-tracked — nix flakes only see tracked files")
	case target.Exists == imports.Present:
		b.WriteString("exists")
	default:
		b.WriteString("could not be checked")
	}
	return &Hover{
		Contents: MarkupContent{Kind: "markdown", Value: b.String()},
		Range:    toProtocolRange(target.Range),
	}
}
