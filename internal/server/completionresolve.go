package server

import (
	"context"
	"encoding/json"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/drvattrs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
)

// completionResolve answers completionItem/resolve. The completion list ships
// documented items (options, packages, well-known helpers) without their
// markdown to stay lean; the client echoes the full item — including the opaque
// Data payload — back here when one is selected, and this fills the deferred
// Documentation. It is a purely cosmetic enrichment, so a missing
// Data, an unloaded index, or an unknown entry all round-trip the item unchanged.
func (h *Handler) completionResolve(ctx context.Context, params json.RawMessage) (any, error) {
	item, err := decode[CompletionItem]("completionItem/resolve", params)
	if err != nil {
		return nil, err
	}
	if item.Data == nil {
		return item, nil
	}
	switch item.Data.Source {
	case "option":
		h.resolveOptionDoc(&item)
	case "package":
		h.resolvePackageDoc(&item)
	case "wellknown":
		h.resolveWellknownDoc(&item)
	case "builtin":
		h.resolveBuiltinDoc(ctx, &item)
	case "lib":
		if text := markdown(libMarkdown(h.snapshot(ctx).Dialect, item.Data.Path)); text != nil {
			item.Documentation = text
		}
	case "systemd":
		resolveSetting(&item)
	case "derivation":
		if text, ok := drvattrs.Hover(item.Data.Attr, item.Data.Path); ok {
			item.Documentation = &MarkupContent{Kind: "markdown", Value: text}
		}
	}
	return item, nil
}

// resolveOptionDoc fills an option item's markdown from the options dataset,
// rendering the same channel-linked declarations as option hover via the nearest
// documented prefix of the concrete path. It leaves the item untouched when the
// index is unloaded, the payload carries no path, or no prefix resolves.
func (h *Handler) resolveOptionDoc(item *CompletionItem) {
	if text, _ := optionMarkdown(h.optionViews(item.Data.File), item.Data.Path); text != "" {
		item.Documentation = &MarkupContent{Kind: "markdown", Value: text}
	}
}

// resolvePackageDoc fills a package item's markdown from the packages dataset,
// appending the channel provenance line through the same packageHoverMarkdown
// helper package hover uses. It leaves the item untouched when the index is
// unloaded, the payload carries no attr, or the attr is not a known package.
func (h *Handler) resolvePackageDoc(item *CompletionItem) {
	data, sure := h.packagesOf(item.Data.File, item.Data.Input)
	if data == nil || item.Data.Attr == "" {
		return
	}
	doc, ok := data.Index.Lookup(packages.SplitAttr(item.Data.Attr))
	if !ok {
		return
	}
	channel := data.ID.Channel
	if !sure {
		unversioned := *doc
		unversioned.Version = ""
		doc, channel = &unversioned, ""
	}
	item.Documentation = &MarkupContent{Kind: "markdown", Value: packageHoverMarkdown(doc, channel)}
}

// resolveWellknownDoc fills a well-known helper item's markdown from the curated
// table. These are not channel data, so no provenance line is appended. It
// leaves the item untouched when the payload carries no attr or the attr is not
// a known helper.
func (h *Handler) resolveWellknownDoc(item *CompletionItem) {
	if item.Data.Attr == "" {
		return
	}
	doc, ok := packages.Wellknown(item.Data.Attr)
	if !ok {
		return
	}
	item.Documentation = &MarkupContent{Kind: "markdown", Value: doc.Markdown()}
}
