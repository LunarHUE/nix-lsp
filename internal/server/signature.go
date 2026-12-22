package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// SignatureHelp is the result of textDocument/signatureHelp.
type SignatureHelp struct {
	Signatures      []SignatureInformation `json:"signatures"`
	ActiveSignature int                    `json:"activeSignature"`
	ActiveParameter int                    `json:"activeParameter"`
}

// SignatureInformation is one function.
type SignatureInformation struct {
	Label         string                 `json:"label"`
	Documentation *MarkupContent         `json:"documentation,omitempty"`
	Parameters    []ParameterInformation `json:"parameters"`
}

// ParameterInformation is one argument. Label holds UTF-16 offsets into the
// signature's label.
type ParameterInformation struct {
	Label         [2]int         `json:"label"`
	Documentation *MarkupContent `json:"documentation,omitempty"`
}

// signatureHelp answers textDocument/signatureHelp. Editors ask it while someone
// types, so whatever goes wrong the answer is null and not an error.
func (h *Handler) signatureHelp(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams](lsp.MethodTextDocumentSignatureHelp, params)
	if err != nil {
		return nil, nil
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil || !doc.isNix() {
		return nil, nil
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, nil
	}
	help, ok := h.callAt(ctx, doc, file, doc.tree.OffsetAt(syntax.Position(decoded.Position)))
	if !ok {
		return nil, nil
	}
	label := help.Label()
	info := SignatureInformation{Label: label.Text, Parameters: []ParameterInformation{}}
	text := signature.Summary(help.Function.Doc)
	if help.Function.Type != "" {
		text = strings.TrimSpace(nixFence(help.Function.Type) + "\n\n" + text)
	}
	info.Documentation = markdown(text)
	for i, part := range label.Parts {
		info.Parameters = append(info.Parameters, ParameterInformation{Label: part, Documentation: markdown(label.Docs[i])})
	}
	return &SignatureHelp{Signatures: []SignatureInformation{info}, ActiveParameter: label.Active}, nil
}

// markdown returns nil for no text.
func markdown(text string) *MarkupContent {
	if text == "" {
		return nil
	}
	return &MarkupContent{Kind: "markdown", Value: text}
}

// callAt returns the call at offset in doc, whose scopes are file. It reads the
// files that the function comes from again each time, unless an editor has them open.
func (h *Handler) callAt(ctx context.Context, doc *document, file *scopes.File, offset int) (signature.Help, bool) {
	// Half-typed code is analyzed again, so a file that is not listed is doc.
	paths := make(map[*scopes.File]string)
	load := func(from *scopes.File, node syntax.Node) *scopes.File {
		source, ok := paths[from]
		if !ok {
			source = doc.path
		}
		ref, ok := imports.RefOf(node)
		if !ok {
			return nil
		}
		path := h.keeper.Resolve(source, []imports.Ref{ref})[0].Path
		target := doc.snap.file(path)
		if target == nil {
			return nil
		}
		next, err := target.Scopes(ctx)
		if err != nil {
			return nil
		}
		paths[next] = path
		return next
	}
	lib := func(path []string) *signature.Function {
		entry, _ := libdoc.Lookup(path)
		if entry.Kind == libdoc.Builtin {
			return signature.Builtin(libDialect(file.Dialect, entry), entry.Builtin)
		}
		return entry.Signature
	}
	return signature.At(ctx, doc.tree, file, offset, signature.Sources{Load: load, Lib: lib, Package: libdoc.Builder})
}

// argumentCompletion offers the attributes that the function around pos takes and
// the call does not give yet, the required ones first.
func (h *Handler) argumentCompletion(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *CompletionList {
	offset := doc.tree.OffsetAt(pos)
	help, ok := h.callAt(ctx, doc, file, offset)
	if !ok || help.Set == nil || !help.Set.Naming {
		return nil
	}
	word := help.Set.Word
	typed := string(doc.tree.Content()[word.Start:offset])
	edit := toProtocolRange(syntax.Range{Start: doc.tree.PositionAt(word.Start), End: doc.tree.PositionAt(word.End)})
	argument := help.Argument()
	var items []CompletionItem
	for i, f := range argument.Missing(help.Set.Names) {
		if !strings.HasPrefix(f.Name, typed) {
			continue
		}
		item := CompletionItem{
			Label: f.Name, Kind: completionItemKindField, Documentation: markdown(f.Doc),
			TextEdit: &TextEditItem{Range: edit, NewText: f.Name}, SortText: fmt.Sprintf("%04d", i),
		}
		switch {
		case f.Default != "":
			item.Detail = "? " + firstLine(f.Default)
		case !f.Optional && !argument.Filled:
			item.Detail = "required"
		}
		items = append(items, item)
	}
	if items == nil {
		return nil
	}
	return &CompletionList{Items: items}
}

func firstLine(text string) string {
	line, _, more := strings.Cut(text, "\n")
	if more {
		line += " ..."
	}
	return line
}

// argumentHover describes the attribute at pos when it is an argument of a known
// function.
func (h *Handler) argumentHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	end := signature.WordEnd(doc.tree.Content(), doc.tree.OffsetAt(pos))
	help, ok := h.callAt(ctx, doc, file, end)
	if !ok || help.Formal < 0 || !help.Set.Naming || help.Set.Word.Start == end {
		return nil
	}
	argument := help.Argument()
	f := argument.Formals[help.Formal]
	text := f.Name
	if f.Default != "" {
		text += " ? " + f.Default
	}
	kind := "Argument"
	if !f.Optional && !argument.Filled {
		kind = "Required argument"
	}
	parts := []string{nixFence(text), kind + " of `" + help.Function.Name + "`."}
	if f.Doc != "" {
		parts = append(parts, f.Doc)
	}
	if value := valueHoverAt(file, pos); value != nil {
		parts = append(parts, "---", value.Contents.Value)
	}
	word := help.Set.Word
	return wrapValueHover(strings.Join(parts, "\n\n"), syntax.Range{Start: doc.tree.PositionAt(word.Start), End: doc.tree.PositionAt(word.End)})
}
