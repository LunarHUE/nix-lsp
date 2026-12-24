package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wesleybaldwin/nix-lsp/internal/format"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// formatterSetting is nixls.formatter: a program with its arguments, as one text
// or as a list. The zero value looks for a known formatter.
type formatterSetting struct {
	mu      sync.Mutex
	command []string
	bad     bool
	// missing is set once the user was told that there is no formatter.
	missing atomic.Bool
	// folders are the ones opened at initialize.
	folders []string
}

// start keeps the folders of the initialize parameters, so that they are known
// before the workspace is indexed.
func (f *formatterSetting) start(params json.RawMessage) {
	var decoded initializeParams
	_ = json.Unmarshal(params, &decoded)
	folders := []string{decoded.RootPath}
	uris := []string{decoded.RootURI}
	for _, folder := range decoded.WorkspaceFolders {
		uris = append(uris, folder.URI)
	}
	for _, uri := range uris {
		if path, err := vfs.URIToPath(uri); err == nil {
			folders = append(folders, path)
		} else {
			folders = append(folders, uri) // project.Discover takes a path here too
		}
	}
	f.mu.Lock()
	f.folders = folders
	f.mu.Unlock()
}

// read takes the setting from settings, if it is there.
func (f *formatterSetting) read(settings json.RawMessage) {
	var decoded struct {
		Formatter json.RawMessage `json:"formatter"`
	}
	if json.Unmarshal(settings, &decoded) != nil || decoded.Formatter == nil {
		return
	}
	var text string
	var command []string
	bad := false
	if json.Unmarshal(decoded.Formatter, &text) == nil {
		command = strings.Fields(text)
	} else {
		bad = json.Unmarshal(decoded.Formatter, &command) != nil
	}
	f.mu.Lock()
	f.command, f.bad = command, bad
	f.mu.Unlock()
}

// find returns the formatter for the file at path. It is never one from the opened
// folders, nor from the repository or flake the file is in.
func (f *formatterSetting) find(path string) ([]string, error) {
	f.mu.Lock()
	command, bad := f.command, f.bad
	f.mu.Unlock()
	if bad {
		return nil, errors.New("nixls.formatter must be a text or a list of texts")
	}
	return format.Find(command, os.Getenv("PATH"), f.roots(path))
}

// roots returns the folders whose programs must not run for the file at path.
func (f *formatterSetting) roots(path string) []string {
	f.mu.Lock()
	roots := slices.Clone(f.folders)
	f.mu.Unlock()
	for _, marker := range []string{".git", "flake.nix"} {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
				roots = append(roots, dir)
				break
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return slices.DeleteFunc(roots, func(root string) bool { return root == "" })
}

// formatting answers textDocument/formatting with the edits of the formatter. When
// that does not work it shows why and changes nothing.
func (h *Handler) formatting(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentParams](lsp.MethodTextDocumentFormatting, params)
	if err != nil {
		return nil, err
	}
	edits := []TextEdit{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil || !doc.isNix() {
		return edits, err
	}
	source := doc.file.Content()
	formatted, err := h.runFormatter(ctx, doc.path, source)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == format.ErrNone && h.formatter.missing.Swap(true) {
		return edits, nil // an editor that formats on save asks each time
	}
	if err != nil {
		h.notifyClient("window/showMessage", messageWarning, err.Error())
		return edits, nil
	}
	// The user may have typed while the formatter ran.
	if now := h.session.Snapshot().file(doc.path); now == nil || !bytes.Equal(now.Content(), source) {
		return edits, nil
	}
	for _, e := range format.Edits(source, formatted) {
		edits = append(edits, TextEdit{
			Range:   toProtocolRange(syntax.Range{Start: doc.tree.PositionAt(e.Start), End: doc.tree.PositionAt(e.End)}),
			NewText: e.Text,
		})
	}
	return edits, nil
}

func (h *Handler) runFormatter(ctx context.Context, path string, source []byte) ([]byte, error) {
	command, err := h.formatter.find(path)
	if err != nil {
		return nil, err
	}
	formatted, err := format.Run(ctx, command, source)
	if err != nil {
		return nil, err
	}
	// A program that prints its help must not replace the file with it.
	if !bytes.Equal(formatted, source) {
		if tree, err := syntax.Parse(formatted); err != nil || tree.Root().HasError() {
			return nil, errors.New(filepath.Base(command[0]) + " printed text that is not valid Nix, so nothing was changed")
		}
	}
	return formatted, nil
}
