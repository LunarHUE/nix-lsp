package server

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	completionItemKindFile   = 17
	completionItemKindFolder = 19

	// maxPathEntries bounds how much of a directory one request reads. The largest
	// directory in nixpkgs has about half as many entries.
	maxPathEntries = 20000
)

// pathCompletion offers the files and directories in the directory that a relative
// path in the file at uri names so far. A name that a path literal cannot hold is
// left out, and a hidden one shows only once a dot is typed.
func pathCompletion(uri string, cctx scopes.CompletionContext) *CompletionList {
	file, err := vfs.URIToPath(uri)
	if err != nil {
		return nil
	}
	dir := filepath.Join(filepath.Dir(file), cctx.Prefix[0])
	entries, more := readDir(dir)
	entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool {
		name := e.Name()
		hidden := strings.HasPrefix(name, ".") && !strings.HasPrefix(cctx.Partial, ".")
		return hidden || !strings.HasPrefix(name, cctx.Partial) || !scopes.IsPathName(name)
	})
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })

	list := &CompletionList{IsIncomplete: more}
	for _, entry := range entries {
		if len(list.Items) == completionItemCap {
			list.IsIncomplete = true
			break
		}
		mode := entry.Type()
		if mode&os.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(dir, entry.Name()))
			if err != nil {
				continue
			}
			mode = info.Mode()
		}
		item := CompletionItem{
			Label:    entry.Name(),
			TextEdit: &TextEditItem{Range: toProtocolRange(cctx.Replace), NewText: entry.Name()},
		}
		switch {
		case mode.IsDir():
			item.Kind, item.Detail = completionItemKindFolder, "directory"
		case mode.IsRegular():
			item.Kind = completionItemKindFile
		default:
			continue
		}
		list.Items = append(list.Items, item)
	}
	if len(list.Items) == 0 {
		return nil
	}
	return list
}

// readDir reads up to maxPathEntries entries of dir and reports whether there are
// more. It asks what dir is first, since opening a FIFO or a device can wait
// forever.
func readDir(dir string) (entries []os.DirEntry, more bool) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, false
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	entries, err = f.ReadDir(maxPathEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return entries, len(entries) == maxPathEntries
}
