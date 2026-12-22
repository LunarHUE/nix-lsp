package server

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rename"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// errRequestFailed is the LSP code for a sound request that cannot be done. The
// editor shows its message.
const errRequestFailed = -32803

type renameParams struct {
	textDocumentPositionParams
	NewName string `json:"newName"`
}

type selectionRangeParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Positions    []protocolPosition     `json:"positions"`
}

// PrepareRenameResult is the name under the cursor, which the editor offers to edit.
type PrepareRenameResult struct {
	Range       protocolRange `json:"range"`
	Placeholder string        `json:"placeholder"`
}

// SelectionRange is a range to select, and the larger one to select after it.
type SelectionRange struct {
	Range  protocolRange   `json:"range"`
	Parent *SelectionRange `json:"parent,omitempty"`
}

// prepareRename answers textDocument/prepareRename: null when there is no name at
// the position, and an error that says why when the name cannot be changed.
func (h *Handler) prepareRename(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams](lsp.MethodTextDocumentPrepareRename, params)
	if err != nil {
		return nil, err
	}
	symbol, _, err := h.renameSymbol(ctx, decoded)
	if err != nil || symbol == nil {
		return nil, renameError(err)
	}
	return PrepareRenameResult{Range: toProtocolRange(symbol.Range), Placeholder: symbol.Name}, nil
}

// rename answers textDocument/rename.
func (h *Handler) rename(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[renameParams](lsp.MethodTextDocumentRename, params)
	if err != nil {
		return nil, err
	}
	symbol, doc, err := h.renameSymbol(ctx, decoded.textDocumentPositionParams)
	if err != nil || symbol == nil {
		return nil, renameError(err)
	}
	result, err := symbol.Rename(ctx, decoded.NewName)
	if err != nil {
		return nil, renameError(err)
	}
	files := []rename.FileEdit{}
	if result.Argument != nil {
		if files, err = h.renameCallers(ctx, result.Argument, doc); err != nil {
			return nil, renameError(err)
		}
	}
	changes := make(map[string][]TextEdit, len(files)+1)
	add := func(uri string, file rename.FileEdit) {
		index := textpos.NewIndex(file.Source)
		for _, e := range file.Edits {
			changes[uri] = append(changes[uri], TextEdit{Range: toProtocolRange(index.RangeAt(e.Start, e.End)), NewText: e.Text})
		}
	}
	add(doc.uri, rename.FileEdit{Source: doc.file.Content(), Edits: result.Edits})
	for _, file := range files {
		add(address(doc.snap, file.Path).URI, file)
	}
	return WorkspaceEdit{Changes: changes}, nil
}

// renameSymbol finds the variable to rename and its document. The symbol is nil
// when there is none.
func (h *Handler) renameSymbol(ctx context.Context, at textDocumentPositionParams) (*rename.Symbol, *document, error) {
	doc, err := h.document(ctx, at.TextDocument.URI)
	if err != nil || doc == nil {
		return nil, nil, err
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, nil, err
	}
	symbol, err := rename.Prepare(doc.tree, file, syntax.Position(at.Position))
	return symbol, doc, err
}

// renameCallers returns the edits in the workspace files that pass argument to
// the function in doc.
func (h *Handler) renameCallers(ctx context.Context, argument *rename.Argument, doc *document) ([]rename.FileEdit, error) {
	state := doc.snap.Disk
	if state == nil {
		// The first discovery is not done yet, and without it no caller is known.
		if err := h.keeper.WaitIdle(ctx); err != nil {
			return nil, err
		}
		if state = h.keeper.State(); state == nil {
			state = &project.State{}
		}
	}
	return argument.Callers(ctx, rename.Workspace{
		Root:    state.Root,
		Paths:   state.Files,
		Dialect: doc.snap.Dialect,
		Read: func(path string) ([]byte, error) {
			if open := doc.snap.Open[path]; open != nil {
				return open.File.Content(), nil
			}
			return vfs.ReadRegular(path)
		},
	}, doc.path)
}

func renameError(err error) error {
	var refusal rename.Refusal
	if errors.As(err, &refusal) {
		return &lsp.ResponseError{Code: errRequestFailed, Message: string(refusal)}
	}
	return err
}

// selectionRange answers textDocument/selectionRange with one chain of growing
// ranges for each position.
func (h *Handler) selectionRange(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[selectionRangeParams](lsp.MethodTextDocumentSelectionRange, params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	chains := make([]*SelectionRange, 0, len(decoded.Positions))
	if doc == nil {
		return chains, nil
	}
	for _, pos := range decoded.Positions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var chain *SelectionRange
		ranges := rename.SelectionRanges(doc.tree, syntax.Position(pos))
		for i := len(ranges) - 1; i >= 0; i-- {
			chain = &SelectionRange{Range: toProtocolRange(ranges[i]), Parent: chain}
		}
		if chain == nil {
			chain = &SelectionRange{Range: protocolRange{Start: pos, End: pos}}
		}
		chains = append(chains, chain)
	}
	return chains, nil
}
