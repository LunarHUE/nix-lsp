package server

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/links"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// DocumentLink is one clickable range and what it opens.
type DocumentLink struct {
	Range  protocolRange `json:"range"`
	Target string        `json:"target"`
}

// documentLink answers textDocument/documentLink with the paths that exist and
// the URLs of a file. A string can end a path.
func (h *Handler) documentLink(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentParams](lsp.MethodTextDocumentDocumentLink, params)
	if err != nil {
		return nil, err
	}
	result := []DocumentLink{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil || !doc.isNix() {
		return result, err
	}
	file, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	all := links.Links(doc.tree)
	for _, built := range file.BuiltPaths(doc.tree) {
		if built.Path != built.Base {
			all = append(all, links.Link{Range: built.Range, Path: scopes.AbsolutePath(filepath.Dir(doc.path), built.Path)})
		}
	}
	slices.SortStableFunc(all, func(a, b links.Link) int {
		return cmp.Or(cmp.Compare(a.Range.Start.Line, b.Range.Start.Line), cmp.Compare(a.Range.Start.Character, b.Range.Start.Character))
	})
	targets := map[string]string{}
	for _, link := range all {
		target := link.URL
		if link.Path != "" {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			known, ok := targets[link.Path]
			if target = known; !ok {
				target = pathTarget(filepath.Dir(doc.path), link.Path)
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
