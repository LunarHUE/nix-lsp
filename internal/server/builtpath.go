package server

import (
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// builtpath.go answers for the strings that end a path, as in `root + "/lib/a.nix"`.

// pathAt resolves the path at pos: a literal, or a string that ends one.
func (h *Handler) pathAt(doc *document, file *scopes.File, pos syntax.Position) (imports.Import, bool) {
	if target, ok := h.importAt(doc, pos); ok {
		return target, true
	}
	if !doc.isNix() {
		return imports.Import{}, false
	}
	built, ok := file.BuiltPathAt(doc.tree, doc.tree.OffsetAt(pos))
	if !ok || built.Path == built.Base {
		return imports.Import{}, false
	}
	folder := filepath.Dir(doc.path)
	literal, err := filepath.Rel(folder, filepath.FromSlash(scopes.AbsolutePath(folder, built.Path)))
	if err != nil {
		return imports.Import{}, false
	}
	target := h.keeper.Resolve(doc.path, []imports.Ref{{Literal: "./" + filepath.ToSlash(literal), Range: built.Range}})[0]
	target.Literal = built.Text
	return target, true
}

// builtPathCompletion offers what is in the folder that a string at pos leads to so far.
func builtPathCompletion(doc *document, file *scopes.File, pos syntax.Position) *CompletionList {
	offset := doc.tree.OffsetAt(pos)
	built, ok := file.BuiltPathAt(doc.tree, offset)
	if !ok {
		return nil
	}
	start := doc.tree.OffsetAt(built.Range.Start)
	name := strings.LastIndexByte(built.Text[:offset-start], '/') + 1
	if name == 0 {
		return nil // before the first slash
	}
	end := len(built.Text)
	if slash := strings.IndexByte(built.Text[offset-start:], '/'); slash >= 0 {
		end = offset - start + slash
	}
	folder := filepath.FromSlash(scopes.AbsolutePath(filepath.Dir(doc.path), built.Base))
	return pathCompletion(filepath.Join(folder, filepath.FromSlash(built.Text[:name])), built.Text[name:offset-start],
		syntax.Range{Start: doc.tree.PositionAt(start + name), End: doc.tree.PositionAt(start + end)})
}
