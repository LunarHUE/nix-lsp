package server

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// flakelens.go shows what flake.lock says about the inputs of the root flake.nix,
// and offers to share an input that is locked twice. It only reads.

// CodeLens is a line above the code that runs Command when clicked.
type CodeLens struct {
	Range   protocolRange `json:"range"`
	Command *Command      `json:"command"`
}

// InlayHint is text the editor draws inside a line.
type InlayHint struct {
	Position    protocolPosition `json:"position"`
	Label       string           `json:"label"`
	PaddingLeft bool             `json:"paddingLeft,omitempty"`
}

type inlayHintParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Range        protocolRange          `json:"range"`
}

// documentEdit is a TextDocumentEdit: the editor drops it when the document has
// another version by then.
type documentEdit struct {
	TextDocument versionedTextDocumentIdentifier `json:"textDocument"`
	Edits        []TextEdit                      `json:"edits"`
}

// lockedFlake returns the inputs of doc and its lock, which is nil when there is
// none or it cannot be read. doc may be nil. It returns no model for any file but
// the root flake.
func lockedFlake(ctx context.Context, doc *document) (*flake.File, *flake.Lock, error) {
	if doc == nil || !doc.isRootFlake() {
		return nil, nil, nil
	}
	model, err := doc.file.FlakeModel(ctx)
	if err != nil {
		return nil, nil, err
	}
	lock, err := flake.ParseLock(doc.state.Lock)
	if err != nil {
		lock = nil
	}
	return model, lock, nil
}

// codeLens answers textDocument/codeLens with the update commands.
func (h *Handler) codeLens(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentParams](lsp.MethodTextDocumentCodeLens, params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	model, lock, err := lockedFlake(ctx, doc)
	if err != nil || model == nil || len(model.Inputs) == 0 {
		return []CodeLens{}, err
	}
	uri := doc.uri
	lenses := []CodeLens{{
		Range:   toProtocolRange(model.InputsRange),
		Command: &Command{Title: "Update all inputs", Command: commandUpdateInputs, Arguments: []any{updateArguments{URI: uri}}},
	}}
	now := h.nix.now()
	for _, input := range model.Inputs {
		summary := lock.LockedSummary(input.Name, now)
		if summary == "" || input.HasTopFollows || !syntax.IsPlainAttr(input.Name) {
			continue
		}
		lenses = append(lenses, CodeLens{
			Range: toProtocolRange(input.NameRange),
			Command: &Command{
				Title:     "Update " + input.Name + " (" + summary + ")",
				Command:   commandUpdateInput,
				Arguments: []any{updateArguments{URI: uri, Name: input.Name}},
			},
		})
	}
	return lenses, nil
}

// inlayHint answers textDocument/inlayHint with the lock entry of each input,
// after its url.
func (h *Handler) inlayHint(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[inlayHintParams](lsp.MethodTextDocumentInlayHint, params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	hints := []InlayHint{}
	model, lock, err := lockedFlake(ctx, doc)
	if err != nil || model == nil || lock == nil {
		return hints, err
	}
	requested := syntax.Range{Start: syntax.Position(decoded.Range.Start), End: syntax.Position(decoded.Range.End)}
	now := h.nix.now()
	for _, input := range model.Inputs {
		at := input.NameRange.End
		if input.HasURL {
			at = input.URLRange.End
		}
		if input.HasTopFollows || !rangesOverlap(syntax.Range{Start: at, End: at}, requested) {
			continue
		}
		if summary := lock.LockedSummary(input.Name, now); summary != "" {
			hints = append(hints, InlayHint{Position: toProtocolPosition(at), Label: summary, PaddingLeft: true})
		}
	}
	return hints, nil
}

// dedupeActions offers, on an input that locks its own copy of another input,
// the follows line that makes them share it.
func (h *Handler) dedupeActions(ctx context.Context, doc *document, requested syntax.Range) []CodeAction {
	model, lock, err := lockedFlake(ctx, doc)
	if err != nil || model == nil || lock == nil {
		return nil
	}
	tree := doc.tree
	var actions []CodeAction
	for _, d := range flake.Duplicates(model, lock) {
		if !touchesInput(tree, d.Input, requested) {
			continue
		}
		after, path, ok := d.Slot(tree)
		if !ok {
			continue
		}
		for i, name := range path {
			path[i] = syntax.QuoteAttr(name)
		}
		target := syntax.QuoteString(d.Target)
		edits, ok := edit.InsertBinding(tree.Content(), after, strings.Join(path, ".")+" = "+target+";")
		if !ok || !edit.Check(ctx, tree.Content(), edits) {
			continue
		}
		actions = append(actions, CodeAction{
			Title: "Add " + syntax.QuoteAttr(d.Input.Name) + ".inputs." + syntax.QuoteAttr(d.Child) + ".follows = " + target,
			Kind:  "quickfix",
			Edit:  h.editFor(doc, edits),
		})
	}
	return actions
}

// touchesInput reports whether requested is on one of the bindings of input.
func touchesInput(tree *syntax.Tree, input *flake.Input, requested syntax.Range) bool {
	if rangesOverlap(input.NameRange, requested) {
		return true
	}
	for _, target := range input.Targets {
		if rangesOverlap(syntax.Range{Start: tree.PositionAt(target.Start()), End: tree.PositionAt(target.End())}, requested) {
			return true
		}
	}
	return false
}

// editFor turns edits of doc into a workspace edit, for its version when it is open
// and the editor knows versions.
func (h *Handler) editFor(doc *document, edits []edit.Edit) *WorkspaceEdit {
	textEdits := toTextEdits(doc.tree, edits)
	h.nix.mu.Lock()
	versioned := h.nix.versionedEdits
	h.nix.mu.Unlock()
	if version := address(doc.snap, doc.path).Version; versioned && version != nil {
		return versionedEdit(doc.uri, *version, textEdits)
	}
	return &WorkspaceEdit{Changes: map[string][]TextEdit{doc.uri: textEdits}}
}

func versionedEdit(uri string, version int, edits []TextEdit) *WorkspaceEdit {
	return &WorkspaceEdit{DocumentChanges: []documentEdit{{
		TextDocument: versionedTextDocumentIdentifier{URI: uri, Version: &version},
		Edits:        edits,
	}}}
}

func toTextEdits(tree *syntax.Tree, edits []edit.Edit) []TextEdit {
	textEdits := make([]TextEdit, 0, len(edits))
	for _, e := range edits {
		textEdits = append(textEdits, TextEdit{
			Range:   protocolRange{Start: toProtocolPosition(tree.PositionAt(e.Start)), End: toProtocolPosition(tree.PositionAt(e.End))},
			NewText: e.Text,
		})
	}
	return textEdits
}
