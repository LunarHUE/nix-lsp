package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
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

// updatable returns doc if it is an open .nix file of the workspace whose version
// the client sent, and what that version is.
func updatable(doc *document) (version int, ok bool) {
	if doc == nil || !doc.isNix() {
		return 0, false
	}
	open := doc.snap.Open[doc.path]
	if _, inside := doc.state.Rel(doc.path); !inside || open == nil || open.Version == nil {
		return 0, false
	}
	return *open.Version, true
}

// hashUpdateAt finds the hash to update at pos in doc.
func (h *Handler) hashUpdateAt(ctx context.Context, doc *document, pos syntax.Position) (hashUpdate, bool) {
	if builds := h.nix.builds; builds != nil && builds.Trusted(doc.state.Root) {
		if field, ok := fetchers.BuildHashAt(doc.tree, pos); ok {
			return hashUpdate{"Update " + field.Attr + " (downloads the dependencies)", field, func(ctx context.Context) ([]byte, error) {
				return builds.BuildHash(ctx, doc.path, doc.file.Content(), field)
			}}, true
		}
	}
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return hashUpdate{}, false
	}
	fetch, ok := fetchers.At(doc.tree, names, pos)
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
func (h *Handler) updateHashActions(ctx context.Context, doc *document, requested syntax.Range) []CodeAction {
	h.nix.mu.Lock()
	supported := h.nix.applyEdit && h.nix.versionedEdits
	h.nix.mu.Unlock()
	if !supported {
		return nil
	}
	version, ok := updatable(doc)
	if !ok {
		return nil
	}
	update, ok := h.hashUpdateAt(ctx, doc, requested.Start)
	if !ok {
		return nil
	}
	at := toProtocolPosition(requested.Start)
	return []CodeAction{{
		Diagnostics: h.outdatedAt(ctx, doc, update.field.Range),
		Title:       update.title,
		Kind:        "quickfix",
		Command: &Command{
			Title:     update.title,
			Command:   commandUpdateHash,
			Arguments: []any{updateHashArguments{URI: doc.uri, Version: version, Position: &at}},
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
	doc, err := h.document(ctx, decoded.URI)
	if err != nil {
		return err
	}
	version, ok := updatable(doc)
	if !ok {
		return badArguments(commandUpdateHash, "not an open file of the workspace: %s", decoded.URI)
	}
	name := filepath.Base(doc.path)
	if version != decoded.Version {
		h.notifyClient("window/showMessage", messageWarning, name+" changed, so nothing was downloaded. Try again.")
		return nil
	}
	update, ok := h.hashUpdateAt(ctx, doc, syntax.Position(*decoded.Position))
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
		now := h.session.Snapshot().Open[doc.path]
		if now == nil || now.Version == nil || *now.Version != version || !bytes.Equal(now.File.Content(), doc.file.Content()) {
			return "", errors.New(name + " changed meanwhile, so it was left alone")
		}
		return "", h.applyEdit(ctx, "Update hash", versionedEdit(doc.uri, version, []TextEdit{{
			Range: toProtocolRange(update.field.Range), NewText: text,
		}}))
	})
	return nil
}

// applyEdit asks the editor to make an edit. The editor checks the version.
func (h *Handler) applyEdit(ctx context.Context, label string, change *WorkspaceEdit) error {
	h.mu.Lock()
	caller := h.caller
	h.mu.Unlock()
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
