package server

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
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

// documentEdit is a TextDocumentEdit: the editor drops it when the document has
// another version by then.
type documentEdit struct {
	TextDocument versionedTextDocumentIdentifier `json:"textDocument"`
	Edits        []TextEdit                      `json:"edits"`
}

// lockedFlake returns the inputs of the root flake at uri and its lock, which is
// nil when there is none. It returns no model for any other file.
func (h *Handler) lockedFlake(ctx context.Context, uri string) (fileID string, model *flake.File, lock *flake.Lock) {
	fileID, ok := h.rootFlakeInputForURI(uri)
	if !ok {
		return "", nil, nil
	}
	model, err := facts.FlakeModel(ctx, h.memo, fileID)
	if err != nil {
		return "", nil, nil
	}
	lock, _, err = facts.FlakeLock(ctx, h.memo)
	if err != nil {
		lock = nil
	}
	return fileID, model, lock
}

// codeLens answers textDocument/codeLens with the update commands.
func (h *Handler) codeLens(ctx context.Context, params json.RawMessage) (any, error) {
	var decoded struct {
		TextDocument textDocumentIdentifier `json:"textDocument"`
	}
	if json.Unmarshal(params, &decoded) != nil {
		return nil, nil
	}
	uri := decoded.TextDocument.URI
	_, model, lock := h.lockedFlake(ctx, uri)
	if model == nil || len(model.Inputs) == 0 {
		return nil, nil
	}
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
	var decoded struct {
		TextDocument textDocumentIdentifier `json:"textDocument"`
		Range        protocolRange          `json:"range"`
	}
	if json.Unmarshal(params, &decoded) != nil {
		return nil, nil
	}
	_, model, lock := h.lockedFlake(ctx, decoded.TextDocument.URI)
	if model == nil || lock == nil {
		return nil, nil
	}
	requested := syntax.Range{Start: syntax.Position(decoded.Range.Start), End: syntax.Position(decoded.Range.End)}
	now := h.nix.now()
	var hints []InlayHint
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
func (h *Handler) dedupeActions(ctx context.Context, uri string, requested syntax.Range) []CodeAction {
	fileID, model, lock := h.lockedFlake(ctx, uri)
	if model == nil || lock == nil {
		return nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}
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
			Edit:  h.editFor(tree, uri, edits),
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

// editFor turns edits of tree into a workspace edit for the open version of uri,
// when the editor knows versions and the buffer still is what tree was read from.
func (h *Handler) editFor(tree *syntax.Tree, uri string, edits []edit.Edit) *WorkspaceEdit {
	textEdits := toTextEdits(tree, edits)
	h.nix.mu.Lock()
	versioned := h.nix.versionedEdits
	h.nix.mu.Unlock()
	if version, open := h.openVersion(uri, tree.Content()); versioned && open {
		return versionedEdit(uri, version, textEdits)
	}
	return &WorkspaceEdit{Changes: map[string][]TextEdit{uri: textEdits}}
}

func versionedEdit(uri string, version int, edits []TextEdit) *WorkspaceEdit {
	return &WorkspaceEdit{DocumentChanges: []documentEdit{{
		TextDocument: versionedTextDocumentIdentifier{URI: uri, Version: version},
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
