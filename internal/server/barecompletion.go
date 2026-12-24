package server

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// barecompletion.go completes a name without a dot before it.

// bareNameCompletion offers the values of the option that the cursor is the value
// of, then local names, then what the enclosing `with`s bring in: lib and builtins
// before packages. Of two things with one name it offers the one Nix would use.
func (h *Handler) bareNameCompletion(d dialect.Dialect, path string, views []optionView, cctx scopes.CompletionContext) *CompletionList {
	list := &CompletionList{Items: optionValues(views, cctx)}
	seen := map[string]bool{}
	for _, item := range list.Items {
		seen[item.Label] = true
	}
	add := func(more *CompletionList, rank string) {
		if more == nil {
			return
		}
		list.IsIncomplete = list.IsIncomplete || more.IsIncomplete
		for _, item := range more.Items {
			// A name that needs quotes only works after a dot.
			if seen[item.Label] || !syntax.IsPlainAttr(item.Label) {
				continue
			}
			seen[item.Label] = true
			if item.SortText == "" {
				item.SortText = item.Label
			}
			item.SortText = rank + item.SortText
			list.Items = append(list.Items, item)
		}
	}
	if cctx.Partial != "" {
		add(h.localNameCompletion(cctx.Bindings, cctx), "0")
	}
	// A local name hides that of a `with` even when the list was cut before it.
	for _, b := range cctx.Bindings {
		seen[b.Name] = true
	}
	held := false
	for depth, set := range cctx.Withs {
		inner := cctx
		inner.Prefix, inner.Names, inner.Input = set.Path, set.Names, set.Input
		// Nobody nests ten of them, and the order of the rest does not matter.
		at := string(rune('0' + min(depth, 9)))
		switch set.Kind {
		case scopes.OriginLib:
			add(libCompletion(d, inner), "1"+at)
		case scopes.OriginGlobal:
			add(h.builtinCompletion(d, inner), "1"+at)
		case scopes.OriginValue, scopes.OriginImport:
			add(setNameCompletion(inner), "1"+at)
		case scopes.OriginPackages:
			held = held || len(cctx.Partial) < withPkgsMinPartial
			add(h.withPkgsCompletion(path, inner), "2"+at)
		}
	}
	if len(list.Items) == 0 {
		return nil
	}
	// The client has to ask again when there are enough letters for packages.
	list.IsIncomplete = list.IsIncomplete || held
	return list
}

// optionValues lists the values of the option at cctx.Prefix when there are few:
// those of a boolean, and of an enum until something is typed, as a name cannot
// start one of its strings.
func optionValues(views []optionView, cctx scopes.CompletionContext) []CompletionItem {
	if len(cctx.Prefix) == 0 {
		return nil
	}
	typ := optionType(views, cctx.Prefix)
	var values []string
	rest, null := strings.CutPrefix(typ, "null or ")
	if rest == "boolean" {
		values = []string{"true", "false"}
	} else if enum, _, ok := options.EnumValues(typ); ok {
		for _, value := range enum {
			values = append(values, syntax.QuoteString(value))
		}
	} else {
		return nil
	}
	if null {
		values = append(values, "null")
	}
	var items []CompletionItem
	for _, value := range values {
		if strings.HasPrefix(value, cctx.Partial) {
			items = append(items, CompletionItem{
				Label: value, Kind: completionItemKindValue, SortText: "0" + value,
				TextEdit: &TextEditItem{Range: toProtocolRange(cctx.Replace), NewText: value},
			})
		}
	}
	return items
}

// listPath replaces each scopes.ListElement in path by the name that the option data
// has for an element of a list. It fails when no option at that place is a list of
// sets.
func listPath(views []optionView, path []string) ([]string, bool) {
	if !slices.Contains(path, scopes.ListElement) {
		return path, true
	}
	for _, view := range views {
		root, ok := view.index.Root()
		if !ok || !hasListPath(root, view.path(path)) {
			continue
		}
		path = slices.Clone(path)
		for i := range path {
			if path[i] == scopes.ListElement {
				path[i] = "*"
			}
		}
		return path, true
	}
	return nil, false
}

// hasListPath reports whether path leads somewhere from at, with a list wherever
// path has one.
func hasListPath(at options.Cursor, path []string) bool {
	if len(path) == 0 {
		return true
	}
	if path[0] == scopes.ListElement {
		next, ok := at.Child("*")
		return ok && hasListPath(next, path[1:])
	}
	if next, ok := at.Child(path[0]); ok && hasListPath(next, path[1:]) {
		return true
	}
	next, ok := at.Wildcard()
	return ok && hasListPath(next, path[1:])
}
