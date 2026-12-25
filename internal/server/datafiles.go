package server

import (
	"container/list"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datafile"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datakeys"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// datafiles.go answers for what comes from a JSON or TOML file of the workspace. The file
// on disk counts, since Nix does not see what an editor has not saved.

const (
	// maxDataFile is the longest file to read.
	maxDataFile = 1 << 20
	// maxDataCache bounds the memory of the files that are kept.
	maxDataCache = 32 << 20
)

// dataFiles keeps what all sessions read of data files.
var dataFiles = newDataCache()

// dataCache keeps the files used last.
type dataCache struct {
	mu      sync.Mutex
	entries map[dataKey]*list.Element
	order   list.List // of dataEntry, the one used last first
	size    int
}

func newDataCache() *dataCache { return &dataCache{entries: map[dataKey]*list.Element{}} }

type dataKey struct {
	path string
	toml bool
}

type dataEntry struct {
	key   dataKey
	stamp string
	size  int
	file  *datafile.File // nil if Nix cannot read it, or perhaps not
}

// entrySize is what an entry counts besides its file.
const entrySize = 1 << 10

// read returns the file at key as it is now, or nil if Nix cannot read it for certain.
func (c *dataCache) read(key dataKey) *datafile.File {
	stamp := project.FileStamp(key.path)
	c.mu.Lock()
	if at := c.entries[key]; at != nil {
		if entry := at.Value.(dataEntry); entry.stamp == stamp && stamp != "" {
			c.order.MoveToFront(at)
			c.mu.Unlock()
			return entry.file
		}
		c.drop(at)
	}
	c.mu.Unlock()

	entry := dataEntry{key: key, stamp: stamp, size: entrySize}
	content, err := vfs.ReadRegularAfter(key.path, func(size int64) error {
		if size > maxDataFile {
			return errors.New("too long")
		}
		return nil
	})
	if err == nil && len(content) <= maxDataFile {
		format := datafile.JSON
		if key.toml {
			format = datafile.TOML
		}
		if file, err := datafile.Parse(format, content); err == nil {
			entry.file, entry.size = file, entrySize+file.Size
		}
	}
	if stamp == "" {
		return entry.file
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if at := c.entries[key]; at != nil {
		c.drop(at) // somebody else read it meanwhile
	}
	c.entries[key] = c.order.PushFront(entry)
	for c.size += entry.size; c.size > maxDataCache; {
		c.drop(c.order.Back())
	}
	return entry.file
}

func (c *dataCache) drop(at *list.Element) {
	entry := c.order.Remove(at).(dataEntry)
	delete(c.entries, entry.key)
	c.size -= entry.size
}

// dataFile is a file with the place it is at.
type dataFile struct {
	*datafile.File
	path string
	rel  string // to the root of the workspace
	// secret says that no value may be shown.
	secret bool
}

// openData reads the file at path if it is in the workspace, also after following links.
func openData(state *project.State, path string, toml bool) (dataFile, bool) {
	rel, inside := state.Rel(path)
	if !inside {
		return dataFile{}, false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return dataFile{}, false
	}
	realRel, inside := state.Rel(real)
	if !inside {
		return dataFile{}, false
	}
	file := dataFiles.read(dataKey{path, toml})
	if file == nil {
		return dataFile{}, false
	}
	return dataFile{file, path, rel, file.Secret || datafile.SecretName(rel) || datafile.SecretName(realRel)}, true
}

// dataRef returns the path of o, which source reads.
func dataRef(source string, o scopes.Origin) (imports.Ref, bool) {
	literal := filepath.FromSlash(o.Path)
	if filepath.IsAbs(literal) {
		var err error
		if literal, err = filepath.Rel(filepath.Dir(source), literal); err != nil {
			return imports.Ref{}, false
		}
	}
	return imports.Ref{Literal: "./" + filepath.ToSlash(literal)}, true
}

// openDataOf reads the file that o, a value in doc, comes from.
func (h *Handler) openDataOf(doc *document, o scopes.Origin) (dataFile, bool) {
	ref, ok := dataRef(doc.path, o)
	if !ok {
		return dataFile{}, false
	}
	target := h.keeper.Resolve(doc.path, []imports.Ref{ref})[0]
	if target.Exists != imports.Present || target.ViaDefault {
		return dataFile{}, false
	}
	return openData(doc.state, target.Path, o.TOML)
}

// dataAt returns the key of a data file that the name at pos stands for.
func (h *Handler) dataAt(doc *document, names *scopes.File, pos syntax.Position) (in dataFile, key *datafile.Key, name scopes.Name, ok bool) {
	o, name, ok := names.DataAt(doc.tree, pos)
	if !ok {
		return in, nil, name, false
	}
	if in, ok = h.openDataOf(doc, o); !ok {
		return in, nil, name, false
	}
	found := in.Find(o.Rest)
	return in, found.Key, name, len(found.Missing) == 0
}

// dataHover shows the value of a key, and where the file has it.
func (h *Handler) dataHover(doc *document, names *scopes.File, pos syntax.Position) *Hover {
	in, key, name, ok := h.dataAt(doc, names, pos)
	if !ok {
		return nil
	}
	line := in.Range(key).Start.Line
	text := "**" + plainLine(key.Name) + "** — from " + fileLink(in.rel, address(doc.snap, in.path).URI, line)
	switch long := key.Value.Long(); {
	case in.secret:
		text += "\n\nThe value is hidden, because the file may have secrets."
	case long == "":
		text += "\n\nNix may not read this value as it is written."
	default:
		text += "\n\n" + fence("nix", long)
	}
	return wrapValueHover(text, name.Range)
}

// dataDefinition returns where a data file has the key that is selected at pos.
func (h *Handler) dataDefinition(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	if !doc.isNix() {
		return nil, nil
	}
	names, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	in, key, name, ok := h.dataAt(doc, names, pos)
	if !ok || len(name.Path) == 0 { // a name of its own leads to its binding
		return nil, nil
	}
	return &Location{URI: address(doc.snap, in.path).URI, Range: toProtocolRange(in.Range(key))}, nil
}

// dataKeyCompletion offers the keys of a set in a data file.
func (h *Handler) dataKeyCompletion(doc *document, cctx scopes.CompletionContext) *CompletionList {
	in, ok := h.openDataOf(doc, cctx.Import)
	if !ok {
		return nil
	}
	found := in.Find(cctx.Import.Rest)
	if len(found.Missing) > 0 {
		return nil
	}
	details := map[string]string{}
	for _, key := range found.Value.Keys {
		cctx.Names = append(cctx.Names, key.Name)
		if !in.secret {
			details[key.Name] = key.Value.Short()
		}
	}
	completions := setNameCompletion(cctx)
	if completions != nil {
		for i := range completions.Items {
			completions.Items[i].Detail = details[completions.Items[i].Label]
		}
	}
	return completions
}

// dataReads are the reads in one file, and the files that they are from.
type dataReads struct {
	reads []scopes.DataRead
	refs  []imports.Ref
	from  []dataKey // of each ref, with the path as the reads have it
}

func dataReadsOf(tree *syntax.Tree, names *scopes.File, source string) (d dataReads) {
	d.reads = names.DataReads(tree)
	for _, read := range d.reads {
		key := dataKey{read.From.Path, read.From.TOML}
		if slices.Contains(d.from, key) {
			continue
		}
		if ref, ok := dataRef(source, read.From); ok {
			d.refs, d.from = append(d.refs, ref), append(d.from, key)
		}
	}
	return d
}

// stampsOf says how the files are now. It must run before anything reads them.
func stampsOf(files []imports.Import) map[string]string {
	stamps := map[string]string{}
	for _, file := range files {
		stamps[file.Path] = project.FileStamp(file.Path)
	}
	return stamps
}

// missing reports the keys that do not exist. targets are where the refs lead.
func (d dataReads) missing(tree *syntax.Tree, names *scopes.File, state *project.State, targets []imports.Import) []diag.Published {
	if len(d.reads) == 0 {
		return nil
	}
	return datakeys.Check(tree, names, d.reads, func(o scopes.Origin) *datafile.File {
		i := slices.Index(d.from, dataKey{o.Path, o.TOML})
		if i < 0 || !nixSees(state, targets[i]) {
			return nil
		}
		in, ok := openData(state, targets[i].Path, o.TOML)
		if !ok {
			return nil
		}
		return in.File
	})
}

// nixSees reports whether Nix reads the target as it is on disk for certain. A flake
// leaves out what git does not track.
func nixSees(state *project.State, target imports.Import) bool {
	return target.Exists == imports.Present && !target.ViaDefault &&
		(target.Git == imports.Tracked || target.Git == imports.GitUnknown && !state.HasGit())
}

// dataKeyActions offers the names that a missing key can be a slip of. An editor asks for
// actions each time the cursor moves, so this reads files only for a shown diagnostic.
func (h *Handler) dataKeyActions(ctx context.Context, doc *document, names *scopes.File, shown []protocolDiagnostic, requested syntax.Range) []CodeAction {
	if !slices.ContainsFunc(shown, func(d protocolDiagnostic) bool { return d.Code == datakeys.CodeMissingDataKey }) {
		return nil
	}
	d := dataReadsOf(doc.tree, names, doc.path)
	return changeActions(ctx, doc, d.missing(doc.tree, names, doc.state, h.keeper.Resolve(doc.path, d.refs)), requested)
}

// changeActions offers the names that may have been meant by those of found in the
// requested range.
func changeActions(ctx context.Context, doc *document, found []diag.Published, requested syntax.Range) (actions []CodeAction) {
	for _, found := range found {
		if !rangesOverlap(found.Range, requested) {
			continue
		}
		start, end := doc.tree.OffsetAt(found.Range.Start), doc.tree.OffsetAt(found.Range.End)
		for _, name := range found.Fixes {
			title := "Change to '" + strings.Trim(name, `"`) + "'"
			actions = appendEditAction(ctx, actions, title, found.Diagnostic, doc.tree, doc.uri, []edit.Edit{{Start: start, End: end, Text: name}})
		}
	}
	return actions
}
