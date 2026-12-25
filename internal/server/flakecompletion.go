package server

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// LSP CompletionItemKind values used across the completion handlers.
const (
	// completionItemKindFunction marks a well-known nixpkgs helper (mkShell, ...).
	completionItemKindFunction = 3
	// completionItemKindField marks a leaf option or a full package attribute.
	completionItemKindField = 5
	// completionItemKindVariable is used for every flake input-name completion and
	// for lexically visible local names.
	completionItemKindVariable = 6
	// completionItemKindModule marks an option group or an intermediate package
	// attribute segment (one that has deeper attributes under it).
	completionItemKindModule = 9
	// completionItemKindValue marks a legal enum member offered inside the string
	// value of an enum-typed option.
	completionItemKindValue = 12
)

// CompletionItem is one LSP completion candidate. Every item sets a TextEdit, so
// a partially typed name is replaced rather than appended to. Documentation and
// SortText are optional.
type CompletionItem struct {
	Label         string          `json:"label"`
	Kind          int             `json:"kind,omitempty"`
	Detail        string          `json:"detail,omitempty"`
	Documentation *MarkupContent  `json:"documentation,omitempty"`
	TextEdit      *TextEditItem   `json:"textEdit,omitempty"`
	SortText      string          `json:"sortText,omitempty"`
	Data          *CompletionData `json:"data,omitempty"`
}

// CompletionData is the opaque payload a documented completion item carries so
// completionItem/resolve can fill in its Documentation on demand rather than
// rendering full markdown for every item in the list. LSP round-trips the data
// field verbatim, so it stays minimal and versionless: Source selects the
// dataset ("option", "package", "wellknown", "builtin", "lib", "derivation" or "systemd") and Path/Attr
// identify the entry to look up. Items with nothing to resolve (groups, locals) carry no Data.
type CompletionData struct {
	Source string   `json:"source"`
	Path   []string `json:"path,omitempty"`
	Attr   string   `json:"attr,omitempty"`
	// File is the path of the file the item was offered in, if that is in a nested
	// flake, which can have other data than the root's.
	File string `json:"file,omitempty"`
	// Input is the Origin.Input of the package set that a package is in.
	Input string `json:"input,omitempty"`
}

// TextEditItem is an LSP TextEdit: the range to replace and the text to insert.
type TextEditItem struct {
	Range   protocolRange `json:"range"`
	NewText string        `json:"newText"`
}

// CompletionList is the LSP CompletionList result. The dataset-aware handlers
// return it (LSP accepts either a bare item array or a list); flake completions
// keep returning the bare []CompletionItem for exact behavioral parity.
type CompletionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []CompletionItem `json:"items"`
}

// completion answers textDocument/completion. In a flake.nix it
// first offers declared input names inside a follows target string or the outputs
// formals, exactly as before. When that does not apply, any workspace .nix file
// offers the attributes of a derivation in the arguments of a builder, and otherwise
// falls through to the arguments of the function being called, and then to dataset-
// and scope-aware contextual completion (option paths, nixpkgs attributes, with-pkgs
// names, and lexically visible local names). Every position that matches nothing
// returns null.
func (h *Handler) completion(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams]("completion", params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil || !doc.isNix() {
		return nil, err
	}
	pos := syntax.Position(decoded.Position)

	if doc.isFlake() {
		model, err := doc.file.FlakeModel(ctx)
		if err != nil {
			return nil, err
		}
		if items := flakeCompletionAt(model, doc.tree, pos); len(items) > 0 {
			return items, nil
		}
	}
	file, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	if list := h.unitCompletion(ctx, doc, pos); list != nil {
		return list, nil
	}
	list, builder := derivationCompletion(doc, file, pos)
	if list == nil {
		list = h.argumentCompletion(ctx, doc, file, pos)
	}
	if list != nil {
		return list, nil
	}
	if builder {
		return nil, nil
	}
	if list := builtPathCompletion(doc, file, pos); list != nil {
		return list, nil
	}
	place := scopes.CompletionPlaceAt(doc.tree, pos)
	if list := withSettings(h.contextCompletion(ctx, doc, file, pos, place), doc, place); list != nil {
		return itemsFor(doc, list), nil
	}
	if list, err := ownOutputCompletion(ctx, doc, pos); err != nil || list != nil {
		return list, err
	}
	return nil, nil
}

// itemsFor notes in the items of a nested flake which file they are for.
// completionItem/resolve has only the item to go by.
func itemsFor(doc *document, list *CompletionList) *CompletionList {
	if !doc.snap.flakeOf(doc.path).nested {
		return list
	}
	for _, item := range list.Items {
		if item.Data != nil {
			item.Data.File = doc.path
		}
	}
	return list
}

// flakeCompletionAt returns the input-name completions for pos, or nil when pos
// sits in neither a follows target string nor the outputs formals.
func flakeCompletionAt(file *flake.File, tree *syntax.Tree, pos syntax.Position) []CompletionItem {
	if cctx, ok := scopes.CompletionContextAt(nil, tree, pos); ok && cctx.Kind == scopes.ValueString {
		owner, ok := followsOwner(cctx.Prefix)
		if !ok {
			return nil
		}
		return sortItems(followsItems(file, owner, cctx))
	}
	out := file.Outputs
	if out != nil && out.HasFormals && rangeContainsPosition(out.FormalsRange, pos) {
		if word, ok := scopes.FormalNameAt(tree, pos); ok {
			return sortItems(formalsItems(file, word))
		}
	}
	return nil
}

// followsOwner returns the input X that a path `inputs.X.follows` or
// `inputs.X.inputs.Y.follows` configures. It accepts any nesting depth.
func followsOwner(path []string) (string, bool) {
	n := len(path)
	if n < 3 || n%2 == 0 || path[n-1] != "follows" {
		return "", false
	}
	for i := 0; i < n-1; i += 2 {
		if path[i] != "inputs" {
			return "", false
		}
	}
	return path[1], true
}

// followsItems offers every declared input except owner, the input whose own
// follows is being written. A target with a slash names an input of another
// flake, which is not known here, so it matches nothing.
func followsItems(file *flake.File, owner string, cctx scopes.CompletionContext) []CompletionItem {
	var items []CompletionItem
	for _, in := range file.Inputs {
		text := syntax.EscapeString(in.Name)
		if in.Name != owner && strings.HasPrefix(text, cctx.Partial) {
			items = append(items, inputCompletionItem(in, cctx.Replace, text))
		}
	}
	return items
}

// formalsItems offers every declared input not already destructured in the
// outputs formals, plus `self` when it too is absent. A formal cannot be quoted,
// so an input whose name needs quotes is left out.
func formalsItems(file *flake.File, word syntax.Range) []CompletionItem {
	formals := file.Outputs.Formals
	items := make([]CompletionItem, 0, len(file.Inputs)+1)
	for _, in := range file.Inputs {
		if _, present := formals[in.Name]; present || !syntax.IsPlainAttr(in.Name) {
			continue
		}
		items = append(items, inputCompletionItem(in, word, in.Name))
	}
	if _, present := formals["self"]; !present {
		items = append(items, CompletionItem{
			Label:    "self",
			Kind:     completionItemKindVariable,
			Detail:   "flake self reference",
			TextEdit: &TextEditItem{Range: toProtocolRange(word), NewText: "self"},
		})
	}
	return items
}

func inputCompletionItem(in *flake.Input, replace syntax.Range, text string) CompletionItem {
	item := CompletionItem{
		Label:    in.Name,
		Kind:     completionItemKindVariable,
		TextEdit: &TextEditItem{Range: toProtocolRange(replace), NewText: text},
	}
	if in.HasURL {
		item.Detail = in.URL
	}
	return item
}

func sortItems(items []CompletionItem) []CompletionItem {
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}
