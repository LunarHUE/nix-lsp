package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/links"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// DocumentLink is one clickable range and what it opens.
type DocumentLink struct {
	Range  protocolRange `json:"range"`
	Target string        `json:"target"`
}

// documentLink answers textDocument/documentLink with the paths that exist and
// the URLs of a file.
func (h *Handler) documentLink(ctx context.Context, params json.RawMessage) (any, error) {
	var decoded struct {
		TextDocument textDocumentIdentifier `json:"textDocument"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		return nil, nil
	}
	uri := decoded.TextDocument.URI
	fileID, ok := h.optionFileInputForURI(uri)
	if !ok {
		return nil, nil
	}
	path, err := vfs.URIToPath(uri)
	if err != nil {
		return nil, nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil, nil
	}
	result := []DocumentLink{}
	targets := map[string]string{}
	for _, link := range links.Links(tree) {
		target := link.URL
		if link.Path != "" {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if target, ok = targets[link.Path]; !ok {
				target = pathTarget(filepath.Dir(path), link.Path)
				targets[link.Path] = target
			}
		}
		if target != "" {
			result = append(result, DocumentLink{Range: toProtocolRange(link.Range), Target: target})
		}
	}
	return result, nil
}

// pathTarget returns the URI of the file that a path literal in dir opens. For a
// directory that is its default.nix. It returns "" when there is no such file.
func pathTarget(dir, literal string) string {
	path := literal
	if rest, ok := strings.CutPrefix(literal, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(home, rest)
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		path = filepath.Join(path, "default.nix")
		info, err = os.Stat(path)
	}
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	uri, err := vfs.PathToURI(path)
	if err != nil {
		return ""
	}
	return uri
}
