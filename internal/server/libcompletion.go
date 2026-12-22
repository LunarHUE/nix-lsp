package server

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// libCompletion offers the names below a path in nixpkgs' lib. completionResolve
// fills in the documentation.
func libCompletion(cctx scopes.CompletionContext) *CompletionList {
	edit := toProtocolRange(cctx.Replace)
	var items []CompletionItem
	for _, name := range libdoc.Complete(cctx.Prefix, cctx.Partial) {
		item := CompletionItem{
			Label: name.Name, Kind: completionItemKindFunction,
			TextEdit: &TextEditItem{Range: edit, NewText: syntax.QuoteAttr(name.Name)},
			Data:     &CompletionData{Source: "lib", Path: append(slices.Clone(cctx.Prefix), name.Name)},
		}
		switch name.Kind {
		case libdoc.Set:
			item.Kind = completionItemKindModule
		case libdoc.Value:
			item.Kind = completionItemKindValue
		}
		items = append(items, item)
	}
	if items == nil {
		return nil
	}
	return &CompletionList{Items: items}
}
