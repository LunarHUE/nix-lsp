package server

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// libCompletion offers the names below a path in nixpkgs' lib. completionResolve
// fills in the documentation. A builtin that the dialect lacks and lib has no version
// of comes last and says why, as after `builtins.`.
func libCompletion(d dialect.Dialect, cctx scopes.CompletionContext) *CompletionList {
	edit := toProtocolRange(cctx.Replace)
	var items []CompletionItem
	for _, name := range libdoc.Complete(cctx.Prefix, cctx.Partial) {
		item := CompletionItem{
			Label: name.Name, Kind: completionItemKindFunction, SortText: "0" + name.Name,
			TextEdit: &TextEditItem{Range: edit, NewText: syntax.QuoteAttr(name.Name)},
			Data:     &CompletionData{Source: "lib", Path: append(slices.Clone(cctx.Prefix), name.Name)},
		}
		switch name.Kind {
		case libdoc.Set:
			item.Kind = completionItemKindModule
		case libdoc.Value:
			item.Kind = completionItemKindValue
		}
		if b, ok := dialect.LookupBuiltin(name.Builtin); ok && !name.Fallback {
			if lacks := d.Builtin(b); !lacks.OK() {
				item.Detail, item.SortText = lacks.Reason, "1"+name.Name
			}
		}
		items = append(items, item)
	}
	if items == nil {
		return nil
	}
	return &CompletionList{Items: items}
}
