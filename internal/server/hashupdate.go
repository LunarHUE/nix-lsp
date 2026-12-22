package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// hashupdate.go offers to download what a fetcher does and to write its hash.
// Offering it only reads the open document.

// buildHasher computes the hashes that only a build can: vendorHash, cargoHash
// and npmDepsHash. That build runs code from the workspace, so nothing is offered
// or run unless Trusted says yes, and it is asked again at the click.
type buildHasher interface {
	// Trusted reports whether the user lets code from the workspace root run.
	Trusted(root string) bool
	// BuildHash returns the hash for field, which stands in source, the open
	// version of the file at path. It stops when ctx is done.
	BuildHash(ctx context.Context, path string, source []byte, field fetchers.HashField) ([]byte, error)
}

// updateHashArguments is the argument of commandUpdateHash. It holds no address:
// the server reads that from its copy of the document.
type updateHashArguments struct {
	URI      string            `json:"uri"`
	Version  int               `json:"version"`
	Position *protocolPosition `json:"position"`
}

type applyEditParams struct {
	Label string        `json:"label"`
	Edit  WorkspaceEdit `json:"edit"`
}

// hashUpdate is a hash that can be computed.
type hashUpdate struct {
	title   string
	field   fetchers.HashField
	compute func(context.Context) ([]byte, error)
}

// openWorkspaceFile returns the open buffer of a .nix file in the workspace.
func (h *Handler) openWorkspaceFile(uri string) (file vfs.File, root string, ok bool) {
	path, err := vfs.URIToPath(uri)
	workspace, found := h.Workspace()
	if err != nil || !found || filepath.Ext(path) != ".nix" || !withinRoot(workspace.Root, path) {
		return vfs.File{}, "", false
	}
	// Do not read a file that is not open.
	if open, err := h.vfs.Snapshot().HasOverlay(path); err != nil || !open {
		return vfs.File{}, "", false
	}
	file, err = h.vfs.Snapshot().ReadFile(path)
	return file, workspace.Root, err == nil && file.Overlay
}

// openVersion returns the version of the open document uri if it still holds
// content.
func (h *Handler) openVersion(uri string, content []byte) (int, bool) {
	path, err := vfs.URIToPath(uri)
	if err != nil {
		return 0, false
	}
	file, err := h.vfs.Snapshot().ReadFile(path)
	return int(file.Version), err == nil && file.Overlay && bytes.Equal(file.Content, content)
}

// hashUpdateAt finds the hash to update at pos in file.
func (h *Handler) hashUpdateAt(ctx context.Context, file vfs.File, root string, pos syntax.Position) (hashUpdate, bool) {
	fileID := facts.FileInputFor(h.memo, file.Path, file.Hash, file.Content)
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return hashUpdate{}, false
	}
	if builds := h.nix.builds; builds != nil && builds.Trusted(root) {
		if field, ok := fetchers.BuildHashAt(tree, pos); ok {
			return hashUpdate{"Update " + field.Attr + " (builds the package)", field, func(ctx context.Context) ([]byte, error) {
				return builds.BuildHash(ctx, file.Path, file.Content, field)
			}}, true
		}
	}
	names, err := facts.Scopes(ctx, h.memo, fileID)
	if err != nil || names == nil {
		return hashUpdate{}, false
	}
	fetch, ok := fetchers.At(tree, names, pos)
	if !ok || !fetch.Safe() {
		return hashUpdate{}, false
	}
	address, err := url.Parse(fetch.URL)
	if err != nil {
		return hashUpdate{}, false
	}
	return hashUpdate{"Update hash (downloads from " + address.Host + ")", fetch.Hash, func(ctx context.Context) ([]byte, error) {
		return nixcmd.Hash(ctx, h.nix.runner, fetch)
	}}, true
}

// updateHashActions offers to update the hash at the start of requested. The
// answer comes later as an edit for one version, so the editor must take those.
func (h *Handler) updateHashActions(ctx context.Context, uri string, requested syntax.Range) []CodeAction {
	h.nix.mu.Lock()
	supported := h.nix.applyEdit && h.nix.versionedEdits
	h.nix.mu.Unlock()
	if !supported {
		return nil
	}
	file, root, ok := h.openWorkspaceFile(uri)
	if !ok {
		return nil
	}
	update, ok := h.hashUpdateAt(ctx, file, root, requested.Start)
	if !ok {
		return nil
	}
	at := toProtocolPosition(requested.Start)
	return []CodeAction{{
		Title: update.title,
		Kind:  "quickfix",
		Command: &Command{
			Title:     update.title,
			Command:   commandUpdateHash,
			Arguments: []any{updateHashArguments{URI: uri, Version: int(file.Version), Position: &at}},
		},
	}}
}

// updateHash handles commandUpdateHash.
func (h *Handler) updateHash(ctx context.Context, argument json.RawMessage) error {
	var decoded updateHashArguments
	if err := json.Unmarshal(argument, &decoded); err != nil {
		return badArguments(commandUpdateHash, "%v", err)
	}
	if decoded.Position == nil {
		return badArguments(commandUpdateHash, "no position")
	}
	file, root, ok := h.openWorkspaceFile(decoded.URI)
	if !ok {
		return badArguments(commandUpdateHash, "not an open file of the workspace: %s", decoded.URI)
	}
	name := filepath.Base(file.Path)
	if int(file.Version) != decoded.Version {
		h.notifyClient("window/showMessage", messageWarning, name+" changed, so nothing was downloaded. Try again.")
		return nil
	}
	update, ok := h.hashUpdateAt(ctx, file, root, syntax.Position(*decoded.Position))
	if !ok {
		return badArguments(commandUpdateHash, "no hash to update there")
	}
	h.runNix(ctx, "Updating the hash in "+name, func(ctx context.Context) (string, error) {
		digest, err := update.compute(ctx)
		if err != nil {
			return "", err
		}
		if update.field.Holds(digest) {
			return "The hash in " + name + " is already right.", nil
		}
		text, ok := update.field.Replacement(digest)
		if !ok {
			return "", errors.New("the new hash is of another kind")
		}
		if version, open := h.openVersion(decoded.URI, file.Content); !open || version != decoded.Version {
			return "", errors.New(name + " changed meanwhile, so it was left alone")
		}
		return "", h.applyEdit(ctx, "Update hash", versionedEdit(decoded.URI, decoded.Version, []TextEdit{{
			Range: toProtocolRange(update.field.Range), NewText: text,
		}}))
	})
	return nil
}

// applyEdit asks the editor to make an edit. The editor checks the version.
func (h *Handler) applyEdit(ctx context.Context, label string, change *WorkspaceEdit) error {
	h.mu.RLock()
	caller := h.caller
	h.mu.RUnlock()
	if caller == nil {
		return errors.New("the editor is not connected")
	}
	var result struct {
		Applied       bool   `json:"applied"`
		FailureReason string `json:"failureReason"`
	}
	if err := caller.Call(ctx, lsp.MethodWorkspaceApplyEdit, applyEditParams{Label: label, Edit: *change}, &result); err != nil {
		return err
	}
	if !result.Applied {
		if result.FailureReason != "" {
			return errors.New("the editor did not apply the edit: " + result.FailureReason)
		}
		return errors.New("the editor did not apply the edit")
	}
	return nil
}
