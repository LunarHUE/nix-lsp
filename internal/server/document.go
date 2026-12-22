package server

import (
	"context"
	"path/filepath"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// document is the file one request asks about, as it was when the request came.
type document struct {
	uri   string // as the client spells it
	path  string
	file  *facts.File
	tree  *syntax.Tree
	snap  *Snapshot
	state *project.State // never nil; empty before the first discovery
	names *symbols.Index // which files a search can skip; nil when it is unknown
}

// document returns the file at uri: the buffer if it is open, else the file on
// disk. It is nil without an error if there is no such file. A returned error is a
// bad URI or the end of ctx.
func (h *Handler) document(ctx context.Context, uri string) (*document, error) {
	path, err := uriPath(uri)
	if err != nil {
		return nil, err
	}
	doc := &document{uri: uri, path: path, snap: h.snapshot(ctx), state: &project.State{}, names: &h.symbols.names}
	if doc.snap.Disk != nil {
		doc.state = doc.snap.Disk
	}
	if doc.file = doc.snap.file(path); doc.file == nil {
		return nil, nil
	}
	doc.tree, err = doc.file.Tree(ctx)
	return doc, err
}

// file returns the buffer of an open path and otherwise reads the disk. The facts
// of a file read from disk go away with the request. It is nil if there is nothing
// to read.
func (s *Snapshot) file(path string) *facts.File {
	if doc := s.Open[path]; doc != nil {
		return doc.File
	}
	content, err := vfs.ReadRegular(path)
	if err != nil {
		return nil
	}
	return facts.NewFile(content).In(s.Dialect)
}

// isNix reports whether the features for Nix code apply.
func (d *document) isNix() bool { return filepath.Ext(d.path) == ".nix" }

// isFlake reports whether d is a flake.nix of the workspace, the root's or a nested
// one. Its inputs are its own, even when it has no lock.
func (d *document) isFlake() bool { return d.state.IsFlake(d.path) }

// ownLock returns the lock of a flake.nix, nil when it has none.
func (d *document) ownLock() *flake.Lock {
	if !d.state.OwnsLock(d.path) {
		return nil
	}
	return readLock(d.state.FlakeOf(d.path).Lock)
}

// importAt resolves the static path literal at pos, whatever its context.
func (h *Handler) importAt(doc *document, pos syntax.Position) (imports.Import, bool) {
	return h.resolveOne(doc, imports.AllRefs(doc.tree), func(r syntax.Range) bool { return rangeContainsPosition(r, pos) })
}

// importWithin resolves the import inside outer, if there is exactly one.
func (h *Handler) importWithin(ctx context.Context, doc *document, outer syntax.Range) (imports.Import, bool, error) {
	refs, err := doc.file.Refs(ctx)
	if err != nil {
		return imports.Import{}, false, err
	}
	target, ok := h.resolveOne(doc, refs, func(r syntax.Range) bool { return rangeInside(r, outer) })
	return target, ok, nil
}

func (h *Handler) resolveOne(doc *document, refs []imports.Ref, match func(syntax.Range) bool) (imports.Import, bool) {
	var matched []imports.Ref
	for _, ref := range refs {
		if match(ref.Range) {
			matched = append(matched, ref)
		}
	}
	if len(matched) != 1 {
		return imports.Import{}, false
	}
	return h.keeper.Resolve(doc.path, matched)[0], true
}
