package server

import (
	"context"
	"path/filepath"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// optionHover answers a NixOS option-documentation hover for any workspace .nix
// file. It resolves the static option attribute path under pos from the parsed
// tree, looks it up in the loaded options index (falling back to the nearest
// documented prefix, so hovering a wildcard instance segment like
// systemd.services.demo-web shows the attrsOf doc), and renders the doc as
// markdown headed by the concrete matched path. The two stateVersion options get
// a note about what they mean, with or without the index. It returns nil when the
// position is not on a static option path or no prefix of the path is known.
func (h *Handler) optionHover(ctx context.Context, uri string, pos syntax.Position) *Hover {
	fileID, ok := h.optionFileInputForURI(uri)
	if !ok {
		return nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
	path, r, ok := scopes.OptionPathAt(tree, pos)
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
	doc, matched, ok := data.Index.LookupNearest(path)
	if noted && (!ok || len(matched) < len(path)) {
		return hover
	} else if !ok {
		return nil
	}
	// The hover range stays the hovered segment even when a shorter prefix
	// matched; the header names the matched path so it never overclaims.
	hover.Contents.Value = doc.MarkdownForChannel(matched, data.ID.Channel)
	if noted {
		hover.Contents.Value = note + "\n\n---\n\n" + hover.Contents.Value
	}
	return hover
}

// optionFileInputForURI resolves uri to a readable .nix file, registers its file
// input on the memo engine so the shared ParseTree query can serve it, and
// returns the fileID. It returns ok=false for a file that cannot be read or is
// not a .nix file.
func (h *Handler) optionFileInputForURI(uri string) (string, bool) {
	path, err := vfs.URIToPath(uri)
	if err != nil {
		return "", false
	}
	if filepath.Ext(path) != ".nix" {
		return "", false
	}
	file, err := h.vfs.Snapshot().ReadFile(path)
	if err != nil {
		return "", false
	}
	return facts.FileInputFor(h.memo, file.Path, file.Hash, file.Content), true
}
