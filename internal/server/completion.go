package server

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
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

// contextCompletion serves the dataset- and scope-aware completions for any .nix
// file: NixOS option paths, nixpkgs attributes, bare names, and what else
// scopes.CompletionKind lists. It returns nil (LSP null) for an unclassifiable
// position or a missing dataset. place is that of pos.
func (h *Handler) contextCompletion(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position, place *scopes.CompletionPlace) *CompletionList {
	cctx, ok := place.Context(file)
	if !ok {
		return nil
	}
	var views []optionView
	switch cctx.Kind {
	case scopes.OptionPath, scopes.ValueString, scopes.BareName:
		var under []string
		if h.own.hasPlaces(doc.path) {
			views, under = h.optionViewsIn(doc.path, file.CompletionModuleAt(doc.tree, pos))
		} else {
			views = h.optionViews(doc.path)
		}
		cctx.NeedsModule = cctx.NeedsModule && len(under) == 0
		if cctx.Submodule && len(under) == 0 {
			cctx.Prefix, views = nil, nil // nobody knows whose submodule it is
		}
		path, known := listPath(views, cctx.Prefix)
		if !known && cctx.Kind != scopes.BareName {
			return nil
		}
		cctx.Prefix = path
	}
	if cctx.Import.Kind == scopes.OriginImport {
		cctx.Names = h.importedNames(ctx, doc, cctx.Import)
	}
	if cctx.Passed != nil {
		cctx.Names = h.passedNames(ctx, doc, *cctx.Passed)
	}
	for i := range cctx.Withs {
		if set := &cctx.Withs[i]; set.Kind == scopes.OriginImport {
			set.Names = h.importedNames(ctx, doc, set.Import)
		}
	}
	switch cctx.Kind {
	case scopes.OptionPath:
		return h.optionPathCompletion(doc, pos, views, cctx)
	case scopes.PkgAttr:
		return dropTaken(h.pkgAttrCompletion(doc.path, cctx), cctx)
	case scopes.BareName:
		return h.bareNameCompletion(file.Dialect, doc.path, views, cctx)
	case scopes.ScopeName:
		return h.localNameCompletion(cctx.Bindings, cctx)
	case scopes.SetName:
		return setNameCompletion(cctx)
	case scopes.DataKey:
		return h.dataKeyCompletion(doc, cctx)
	case scopes.PathEntry:
		return pathCompletion(filepath.Join(filepath.Dir(doc.path), cctx.Prefix[0]), cctx.Partial, cctx.Replace)
	case scopes.ValueString:
		return valueStringCompletion(views, cctx)
	case scopes.BuiltinAttr:
		return dropTaken(h.builtinCompletion(file.Dialect, cctx), cctx)
	case scopes.LibAttr:
		return dropTaken(libCompletion(file.Dialect, cctx), cctx)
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
func valueStringCompletion(views []optionView, cctx scopes.CompletionContext) *CompletionList {
	values, _, ok := options.EnumValues(optionType(views, cctx.Prefix))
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
func (h *Handler) optionPathCompletion(doc *document, pos syntax.Position, views []optionView, cctx scopes.CompletionContext) *CompletionList {
	var children []options.Child
	var prefix []string
	if cctx.Home {
		// A system's options come first for a file that looks like one, such as flake.nix.
		system := slices.DeleteFunc(slices.Clone(views), func(v optionView) bool { return v.home })
		children, prefix = h.optionChildren(system, slices.Concat(homePrefix, cctx.Prefix), cctx.Partial)
	}
	if children == nil {
		children, prefix = h.optionChildren(views, cctx.Prefix, cctx.Partial)
	}
	edit := toProtocolRange(cctx.Replace)
	items := make([]CompletionItem, 0)
	for _, child := range children {
		if child.IsOption && cctx.Taken[child.Name] {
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
			path := slices.Concat(prefix, []string{child.Name})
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
	if len(items) == 0 || cctx.NeedsModule && !h.isModule(doc, pos) {
		return nil
	}
	return &CompletionList{Items: items}
}

// isModule reports whether the file is a module by the rule the option diagnostics
// use. Half-typed code can hide the shape they look for, so a tree with the word at
// pos taken out counts as well.
func (h *Handler) isModule(doc *document, pos syntax.Position) bool {
	views := h.optionViews(doc.path)
	for candidate := range scopes.CompletionTrees(doc.tree, pos) {
		if slices.ContainsFunc(views, func(v optionView) bool { return datadiag.IsModule(candidate, v.index) }) {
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
func (h *Handler) pkgAttrCompletion(path string, cctx scopes.CompletionContext) *CompletionList {
	data, sure := h.packagesOf(path, cctx.Input)
	if data == nil {
		return nil
	}
	return pkgSegmentCompletion(data.Index, cctx, sure, syntax.QuoteAttr)
}

// withPkgsCompletion offers the names that an enclosing `with pkgs;` or `with
// pkgs.python3Packages;` supplies. It is the package completion, guarded by a
// minimum fragment length so a one-character fragment does not flood the client. For
// `with pkgs;` it is merged with the curated well-known helpers (mkShell, callPackage, ...) whose
// name carries the fragment. It returns nil when the dataset is unloaded, the
// fragment is too short, or nothing matches.
func (h *Handler) withPkgsCompletion(path string, cctx scopes.CompletionContext) *CompletionList {
	data, sure := h.packagesOf(path, cctx.Input)
	if data == nil {
		return nil
	}
	if len(cctx.Partial) < withPkgsMinPartial {
		return nil
	}

	// A bare name cannot be quoted, so a name that needs quotes is left out.
	list := pkgSegmentCompletion(data.Index, cctx, sure, func(name string) string {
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
		if len(cctx.Prefix) > 0 || !strings.HasPrefix(name, cctx.Partial) || seen[name] {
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
func pkgSegmentCompletion(index *packages.Index, cctx scopes.CompletionContext, sure bool, write func(string) string) *CompletionList {
	ns := cctx.Prefix
	children, more := index.Children(ns, cctx.Partial, completionItemCap)
	edit := toProtocolRange(cctx.Replace)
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
			if sure {
				item.Detail = child.Version
			}
			item.Data = &CompletionData{Source: "package", Attr: packages.JoinAttr(append(slices.Clone(ns), child.Name)), Input: cctx.Input}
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
	incomplete := false
	for _, b := range bindings {
		if !strings.HasPrefix(b.Name, cctx.Partial) || seen[b.Name] || cctx.Taken[b.Name] || !syntax.IsPlainAttr(b.Name) {
			continue
		}
		if len(items) >= completionItemCap {
			incomplete = true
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
	return &CompletionList{IsIncomplete: incomplete, Items: items}
}
