package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// optionHover answers a NixOS option-documentation hover for any workspace .nix
// file. It resolves the static option attribute path under pos from the parsed
// tree, looks it up in the loaded options index (falling back to the nearest
// documented prefix, so hovering a wildcard instance segment like
// systemd.services.demo-web shows the attrsOf doc), and renders the doc as
// markdown headed by the concrete matched path. The two stateVersion options get
// a note about what they mean, with or without the index. When evaluation is on, the
// hover also has the value. It returns nil when the position is not on a static
// option path or no prefix of the path is known.
func (h *Handler) optionHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	path, r, ok := file.OptionPathAt(doc.tree, pos)
	// The lib output of a flake has the name of an option.
	if !ok || path[0] == "lib" && doc.isFlake() {
		return nil
	}
	note, noted := mistakes.StateVersionHover(path)
	// The hover range stays the hovered segment even when a shorter prefix
	// matched; the header names the matched path so it never overclaims.
	text, matched := h.optionMarkdown(doc.path, path)
	if noted && matched < len(path) {
		text = ""
	}
	text = h.evalHover(ctx, doc, path, text)
	switch {
	case noted && text != "":
		text = note + "\n\n---\n\n" + text
	case noted:
		text = note
	case text == "":
		return nil
	}
	return &Hover{Contents: MarkupContent{Kind: "markdown", Value: text}, Range: toProtocolRange(r)}
}
