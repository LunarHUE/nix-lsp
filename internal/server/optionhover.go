package server

import (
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
// a note about what they mean, with or without the index. It returns nil when the
// position is not on a static option path or no prefix of the path is known.
func (h *Handler) optionHover(doc *document, pos syntax.Position) *Hover {
	path, r, ok := scopes.OptionPathAt(doc.tree, pos)
	if !ok {
		return nil
	}
	note, noted := mistakes.StateVersionHover(path)
	hover := &Hover{Contents: MarkupContent{Kind: "markdown", Value: note}, Range: toProtocolRange(r)}
	data := h.options.Snapshot()
	if data == nil && noted {
		return hover
	} else if data == nil {
		return nil
	}
	option, matched, ok := data.Index.LookupNearest(path)
	if noted && (!ok || len(matched) < len(path)) {
		return hover
	} else if !ok {
		return nil
	}
	// The hover range stays the hovered segment even when a shorter prefix
	// matched; the header names the matched path so it never overclaims.
	hover.Contents.Value = option.MarkdownForChannel(matched, data.ID.Channel)
	if noted {
		hover.Contents.Value = note + "\n\n---\n\n" + hover.Contents.Value
	}
	return hover
}
