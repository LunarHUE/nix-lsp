package server

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/drvattrs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// derivation.go is about the attributes that mkDerivation and the other builders of
// nixpkgs take.

// derivationHover documents the attribute named at pos, with its value below, or
// returns nil.
func derivationHover(doc *document, file *scopes.File, pos syntax.Position) *Hover {
	call, ok := drvattrs.At(doc.tree, file, pos)
	if !ok || !call.OnName {
		return nil
	}
	text, ok := drvattrs.Hover(call.Builder, call.Path)
	if !ok {
		return nil
	}
	if value := valueHoverAt(file, pos); value != nil {
		text += "\n\n---\n\n" + value.Contents.Value
	}
	return wrapValueHover(text, call.Name)
}

// derivationCompletion offers the attributes a builder takes. It returns false where
// another completion may answer. In the arguments of a builder none may, because a
// name there is no option.
func derivationCompletion(doc *document, file *scopes.File, pos syntax.Position) (*CompletionList, bool) {
	slot, ok := drvattrs.SlotAt(doc.tree, file, pos)
	if !ok {
		return nil, false
	}
	var items []CompletionItem
	for _, attr := range drvattrs.Complete(slot.Builder, slot.Path, slot.Prefix, slot.Set) {
		item := CompletionItem{
			Label:    attr.Name,
			Kind:     completionItemKindField,
			Detail:   attr.Type,
			SortText: "1" + attr.Name,
			TextEdit: &TextEditItem{Range: toProtocolRange(slot.Replace), NewText: attr.Name},
		}
		if attr.Required {
			item.Detail += ", required"
			item.SortText = "0" + attr.Name
		}
		if slot.License {
			item.Kind = completionItemKindValue
		} else {
			item.Data = &CompletionData{Source: "derivation", Path: append(slices.Clip(slot.Path), attr.Name), Attr: slot.Builder}
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, !slot.License // a value may be any name in scope
	}
	return &CompletionList{Items: items}, true
}
