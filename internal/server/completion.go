package server

import (
	"context"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	// completionItemCap bounds how many items any single contextual completion
	// returns after dedupe; hitting it also marks the list incomplete.
	completionItemCap = 100
	// withPkgsMinPartial is the shortest bare-name fragment that offers with-pkgs
	// completions; a single character would flood the client with nixpkgs attrs.
	withPkgsMinPartial = 2
)

// contextCompletion serves the dataset- and scope-aware completions for any
// workspace .nix file: NixOS option paths, nixpkgs attributes, bare with-pkgs
// names, and lexically visible local names. It resolves the file the same way
// hover does (via the shared ParseTree/Scopes queries over the vfs snapshot, so
// it sees the same mid-edit buffer the client just changed), classifies the
// cursor, and dispatches on the completion kind. It returns nil (LSP null) for a
// file it cannot resolve, an unclassifiable position, or a missing dataset.
func (h *Handler) contextCompletion(ctx context.Context, uri string, pos syntax.Position) *CompletionList {
	fileID, ok := h.optionFileInputForURI(uri)
	if !ok {
		return nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
	file, err := facts.Scopes(ctx, h.memo, fileID)
	if err != nil || file == nil {
		return nil
	}

	cctx, ok := scopes.CompletionContextAt(file, tree, pos)
	if !ok {
		return nil
	}
	switch cctx.Kind {
	case scopes.OptionPath:
		return h.optionPathCompletion(tree, pos, cctx)
	case scopes.PkgAttr:
		return dropTaken(h.pkgAttrCompletion(cctx), cctx)
	case scopes.WithPkgsName:
		return h.withPkgsCompletion(cctx)
	case scopes.LocalName:
		return h.localNameCompletion(scopes.VisibleBindings(file, pos), cctx)
	case scopes.ScopeName:
		return h.localNameCompletion(cctx.Bindings, cctx)
	case scopes.SetName:
		return setNameCompletion(cctx)
	case scopes.PathEntry:
		return pathCompletion(uri, cctx)
	case scopes.ValueString:
		return h.valueStringCompletion(cctx)
	case scopes.BuiltinAttr:
		return dropTaken(h.builtinCompletion(file.Dialect, cctx), cctx)
	}
	return nil
}

// valueStringCompletion offers the legal values of an enum-typed option inside
// its string value: `PermitRootLogin = "pro"` offers "prohibit-password". It
// resolves the option by exact path (Lookup, which honors <name>/* wildcards) —
// not LookupNearest, since a value string belongs to the concrete leaf, never a
// group prefix — parses its enum members with the same parser the type-mismatch
// diagnostic uses, and filters by the typed fragment. Each item's TextEdit
// replaces the whole inside-quotes content, so picking a value overwrites the
// partial. It returns nil (falling through to LSP null) for a non-enum option, an
// unresolvable path, or an unloaded dataset — no other completion is meaningful
// inside a string.
func (h *Handler) valueStringCompletion(cctx scopes.CompletionContext) *CompletionList {
	data := h.options.Snapshot()
	if data == nil {
		return nil
	}
	typ, ok := data.Index.Type(cctx.Prefix)
	if !ok {
		return nil
	}
	values, _, ok := options.EnumValues(typ)
	if !ok {
		return nil
	}
	edit := toProtocolRange(cctx.Replace)
	items := make([]CompletionItem, 0, len(values))
	for _, v := range values {
		text := syntax.EscapeString(v)
		if !strings.HasPrefix(text, cctx.Partial) {
			continue
		}
		items = append(items, CompletionItem{
			Label:    v,
			Kind:     completionItemKindValue,
			TextEdit: &TextEditItem{Range: edit, NewText: text},
		})
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionList{Items: items}
}

// optionPathCompletion offers the completable children of the resolved option
// group, filtered by the typed fragment. A child that is itself a documented
// option is a leaf (Field kind, its type as detail, its rendered doc as
// markdown); an interior-only child is a group (Module kind). Leaves sort before
// groups so a concrete option is offered ahead of a deeper path. An option the set
// already defines is left out, but a group is not, since more can go below it. It
// returns nil when the options dataset is unloaded, nothing matches, or the
// position needs a module and the file is none.
func (h *Handler) optionPathCompletion(tree *syntax.Tree, pos syntax.Position, cctx scopes.CompletionContext) *CompletionList {
	data := h.options.Snapshot()
	if data == nil {
		return nil
	}
	edit := toProtocolRange(cctx.Replace)
	items := make([]CompletionItem, 0)
	for _, child := range data.Index.Children(cctx.Prefix) {
		if !strings.HasPrefix(child.Name, cctx.Partial) || child.IsOption && cctx.Taken[child.Name] {
			continue
		}
		item := CompletionItem{
			Label:    child.Name,
			TextEdit: &TextEditItem{Range: edit, NewText: syntax.QuoteAttr(child.Name)},
		}
		if child.IsOption {
			// A documented node is a leaf even when it also has sub-options. Its
			// markdown is filled lazily on completionItem/resolve, so the item ships
			// with only the type detail and the concrete path resolve looks up.
			path := append(append([]string{}, cctx.Prefix...), child.Name)
			item.Kind = completionItemKindField
			item.Detail = child.Type
			item.Data = &CompletionData{Source: "option", Path: path}
			item.SortText = "0" + child.Name
		} else {
			item.Kind = completionItemKindModule
			item.SortText = "1" + child.Name
		}
		items = append(items, item)
	}
	if len(items) == 0 || cctx.NeedsModule && !isModule(tree, pos, data.Index) {
		return nil
	}
	return &CompletionList{Items: items}
}

// isModule reports whether the file is a module by the rule the option diagnostics
// use. Half-typed code can hide the shape they look for, so a tree with the word at
// pos taken out counts as well.
func isModule(tree *syntax.Tree, pos syntax.Position, index *options.Index) bool {
	for candidate := range scopes.CompletionTrees(tree, pos) {
		if datadiag.IsModule(candidate, index) {
			return true
		}
	}
	return false
}

// dropTaken removes the names that the set around an inherit already has.
func dropTaken(list *CompletionList, cctx scopes.CompletionContext) *CompletionList {
	if list == nil || len(cctx.Taken) == 0 {
		return list
	}
	list.Items = slices.DeleteFunc(list.Items, func(item CompletionItem) bool { return cctx.Taken[item.Label] })
	if len(list.Items) == 0 && !list.IsIncomplete {
		return nil
	}
	return list
}

// setNameCompletion offers the attributes of a set written in the same file.
func setNameCompletion(cctx scopes.CompletionContext) *CompletionList {
	list := &CompletionList{}
	for _, name := range cctx.Names {
		if !strings.HasPrefix(name, cctx.Partial) || cctx.Taken[name] {
			continue
		}
		if len(list.Items) == completionItemCap {
			list.IsIncomplete = true
			break
		}
		list.Items = append(list.Items, CompletionItem{
			Label:    name,
			Kind:     completionItemKindField,
			TextEdit: &TextEditItem{Range: toProtocolRange(cctx.Replace), NewText: syntax.QuoteAttr(name)},
		})
	}
	if len(list.Items) == 0 {
		return nil
	}
	return list
}

// pkgAttrCompletion offers nixpkgs attribute segments under a `pkgs.<path>`
// select. It returns nil when the packages dataset is unloaded or nothing matches.
func (h *Handler) pkgAttrCompletion(cctx scopes.CompletionContext) *CompletionList {
	data := h.packages.Snapshot()
	if data == nil {
		return nil
	}
	return pkgSegmentCompletion(data.Index, cctx.Prefix, cctx.Partial, cctx.Replace, syntax.QuoteAttr)
}

// withPkgsCompletion offers bare nixpkgs attribute names supplied by an enclosing
// `with pkgs;`. It is the empty-prefix package completion, guarded by a minimum
// fragment length so a one-character fragment does not flood the client, then
// merged with the curated well-known helpers (mkShell, callPackage, ...) whose
// name carries the fragment. It returns nil when the dataset is unloaded, the
// fragment is too short, or nothing matches.
func (h *Handler) withPkgsCompletion(cctx scopes.CompletionContext) *CompletionList {
	data := h.packages.Snapshot()
	if data == nil {
		return nil
	}
	if len(cctx.Partial) < withPkgsMinPartial {
		return nil
	}

	// A bare name cannot be quoted, so a name that needs quotes is left out.
	list := pkgSegmentCompletion(data.Index, nil, cctx.Partial, cctx.Replace, func(name string) string {
		if !syntax.IsPlainAttr(name) {
			return ""
		}
		return name
	})
	edit := toProtocolRange(cctx.Replace)
	var items []CompletionItem
	incomplete := false
	if list != nil {
		items = list.Items
		incomplete = list.IsIncomplete
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		seen[item.Label] = true
	}
	// Well-known attrs are not derivations, so they never appear in the dataset;
	// merge those matching the fragment as Function-kind items with no version.
	for _, name := range packages.WellknownNames() {
		if !strings.HasPrefix(name, cctx.Partial) || seen[name] {
			continue
		}
		seen[name] = true
		items = append(items, CompletionItem{
			Label:    name,
			Kind:     completionItemKindFunction,
			TextEdit: &TextEditItem{Range: edit, NewText: name},
			Data:     &CompletionData{Source: "wellknown", Attr: name},
		})
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionList{IsIncomplete: incomplete, Items: items}
}

// pkgSegmentCompletion offers the names below the attribute path ns that carry the
// typed fragment. A package is a Field item with its version; a name that only
// groups packages is a Module item. write gives the text to insert for a name, or
// "" to leave it out. It returns nil when nothing matches.
func pkgSegmentCompletion(index *packages.Index, ns []string, partial string, replace syntax.Range, write func(string) string) *CompletionList {
	children, more := index.Children(ns, partial, completionItemCap)
	edit := toProtocolRange(replace)
	items := make([]CompletionItem, 0, len(children))
	for _, child := range children {
		text := write(child.Name)
		if text == "" {
			continue
		}
		item := CompletionItem{
			Label:    child.Name,
			Kind:     completionItemKindModule,
			TextEdit: &TextEditItem{Range: edit, NewText: text},
		}
		if child.IsPackage {
			// The markdown is filled on resolve, which looks the package up by Attr.
			item.Kind = completionItemKindField
			item.Detail = child.Version
			item.Data = &CompletionData{Source: "package", Attr: packages.JoinAttr(append(slices.Clone(ns), child.Name))}
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionList{IsIncomplete: more, Items: items}
}

// localNameCompletion offers the names of bindings that start with the typed
// fragment. They come innermost scope first, so a shadowing binding wins. It
// returns nil when nothing matches.
func (h *Handler) localNameCompletion(bindings []*scopes.Binding, cctx scopes.CompletionContext) *CompletionList {
	edit := toProtocolRange(cctx.Replace)
	seen := make(map[string]bool)
	items := make([]CompletionItem, 0)
	for _, b := range bindings {
		if !strings.HasPrefix(b.Name, cctx.Partial) || seen[b.Name] || cctx.Taken[b.Name] || !syntax.IsPlainAttr(b.Name) {
			continue
		}
		if len(items) >= completionItemCap {
			break
		}
		seen[b.Name] = true
		items = append(items, CompletionItem{
			Label:    b.Name,
			Kind:     completionItemKindVariable,
			Detail:   bindingKindLabel(b.Kind),
			TextEdit: &TextEditItem{Range: edit, NewText: b.Name},
		})
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionList{Items: items}
}
