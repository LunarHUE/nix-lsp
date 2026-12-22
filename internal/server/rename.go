package server

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rename"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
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
	var decoded textDocumentPositionParams
	if err := json.Unmarshal(params, &decoded); err != nil {
		return nil, nil
	}
	symbol, _, err := h.renameSymbol(ctx, decoded)
	if err != nil || symbol == nil {
		return nil, renameError(err)
	}
	return PrepareRenameResult{Range: toProtocolRange(symbol.Range), Placeholder: symbol.Name}, nil
}

// rename answers textDocument/rename.
func (h *Handler) rename(ctx context.Context, params json.RawMessage) (any, error) {
	var decoded renameParams
	if err := json.Unmarshal(params, &decoded); err != nil {
		return nil, nil
	}
	symbol, tree, err := h.renameSymbol(ctx, decoded.textDocumentPositionParams)
	if err != nil || symbol == nil {
		return nil, renameError(err)
	}
	result, err := symbol.Rename(ctx, decoded.NewName)
	if err != nil {
		return nil, renameError(err)
	}
	files := []rename.FileEdit{}
	if result.Argument != nil {
		if files, err = h.renameCallers(ctx, result.Argument, decoded.TextDocument.URI); err != nil {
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
	add(decoded.TextDocument.URI, rename.FileEdit{Source: tree.Content(), Edits: result.Edits})
	for _, file := range files {
		uri, err := vfs.PathToURI(file.Path)
		if err != nil {
			return nil, err
		}
		add(uri, file)
	}
	return WorkspaceEdit{Changes: changes}, nil
}

// renameSymbol finds the variable to rename, nil when there is none.
func (h *Handler) renameSymbol(ctx context.Context, at textDocumentPositionParams) (*rename.Symbol, *syntax.Tree, error) {
	fileID, ok := h.fileInputForURI(at.TextDocument.URI)
	if !ok {
		return nil, nil, nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil {
		return nil, nil, err
	}
	file, err := facts.Scopes(ctx, h.memo, fileID)
	if err != nil {
		return nil, nil, err
	}
	symbol, err := rename.Prepare(tree, file, syntax.Position(at.Position))
	return symbol, tree, err
}

// renameCallers returns the edits in the workspace files that pass argument to
// the function in the file at uri.
func (h *Handler) renameCallers(ctx context.Context, argument *rename.Argument, uri string) ([]rename.FileEdit, error) {
	target, err := vfs.URIToPath(uri)
	if err != nil {
		return nil, err
	}
	workspace, err := h.WaitForWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	snapshot := h.vfs.Snapshot()
	h.dialect.mu.Lock()
	w := rename.Workspace{Root: workspace.Root, Dialect: h.dialect.current}
	h.dialect.mu.Unlock()
	for _, file := range workspace.Files {
		w.Paths = append(w.Paths, file.Path)
	}
	w.Read = func(path string) ([]byte, error) {
		file, err := snapshot.ReadFile(path)
		return file.Content, err
	}
	return argument.Callers(ctx, w, target)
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
	var decoded selectionRangeParams
	if err := json.Unmarshal(params, &decoded); err != nil {
		return nil, nil
	}
	fileID, ok := h.fileInputForURI(decoded.TextDocument.URI)
	if !ok {
		return nil, nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil {
		return nil, nil
	}
	chains := make([]*SelectionRange, 0, len(decoded.Positions))
	for _, pos := range decoded.Positions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var chain *SelectionRange
		ranges := rename.SelectionRanges(tree, syntax.Position(pos))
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
