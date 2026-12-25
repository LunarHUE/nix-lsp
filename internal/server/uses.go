package server

import (
	"bytes"
	"cmp"
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// uses.go finds the uses of a name in the other files of the workspace. One request
// asks several questions, because one name can be an attribute, a flake output and an
// option at once. They share one pass over the files, which keeps nothing: a file is
// parsed only when its text can hold a use, and dropped before the next.

// search is one question about every file.
type search interface {
	// names returns the names that every file with a use has in its code.
	names() []string
	// mayUse says from the text alone whether a file with the names is worth parsing.
	mayUse(path string, content []byte) bool
	// find returns the uses in doc.
	find(ctx context.Context, doc *document) ([]use, error)
}

// use is a place that names what a search is about.
type use struct {
	path string
	r    syntax.Range
	// declares marks the declaration of an option.
	declares bool
}

// searchWorkers bounds the files that are read at a time. Parsing also waits for
// closedFiles, which other work shares.
const searchWorkers = 8

// usesElsewhere returns the places that use what pos names, beyond the variables of
// the file itself.
func (h *Handler) usesElsewhere(ctx context.Context, doc *document, pos syntax.Position, includeDeclaration bool) ([]Location, error) {
	if !doc.isNix() {
		return nil, nil
	}
	searches, declared, err := h.searchesAt(ctx, doc, pos)
	if err != nil {
		return nil, err
	}
	var locations []Location
	if includeDeclaration {
		locations = declared
	}
	if len(searches) == 0 {
		return locations, nil
	}
	var outputs []textSearch
	for _, s := range searches {
		if s, ok := s.(*outputSearch); ok {
			outputs = append(outputs, s)
		}
	}
	var uses []use // first those outside Nix code
	var failed error
	var text sync.WaitGroup
	text.Go(func() { uses, failed = usesInText(ctx, doc, outputs) })
	found, err := searchFiles(ctx, doc, searches)
	text.Wait()
	if err = cmp.Or(err, failed); err != nil {
		return nil, err
	}
	for i, s := range searches {
		if option, ok := s.(*optionSearch); ok {
			declarations, others := option.settle(doc, found[i])
			if includeDeclaration {
				locations = append(locations, located(doc.snap, declarations)...)
			}
			if len(declarations) == 0 {
				others = h.usesBeside(ctx, doc, pos) // nothing tells what else the name may mean
			}
			found[i] = others
		}
		uses = append(uses, found[i]...)
	}
	if _, file := searches[0].(fileSearch); file && len(uses) == 0 {
		return nil, nil // the start of a file that nothing imports is just a place
	}
	sortUses(uses)
	return append(locations, located(doc.snap, uses)...), nil
}

// searchesAt says what to look for. A name that is defined elsewhere is looked up
// there first, so that a use and its definition give the same answer. declared holds
// the definitions that are known already.
func (h *Handler) searchesAt(ctx context.Context, doc *document, pos syntax.Position) (searches []search, declared []Location, err error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, nil, err
	}
	add := func(at *document, file *scopes.File, pos syntax.Position) {
		def, ok := attrDefinitionAt(file, at.tree, pos)
		if !ok {
			return
		}
		location := Location{URI: at.uri, Range: toProtocolRange(def.r)}
		if slices.Contains(declared, location) {
			return
		}
		declared = append(declared, location)
		searches = append(searches, &attrSearch{h: h, target: at.path, at: location, def: def})
		if s := h.passedUses(ctx, doc, at, def); len(s.loaded) > 0 {
			searches = append(searches, s)
		}
		if flake, ok := closestFlake(at, at.path); ok {
			searches = append(searches, &outputSearch{from: at, flake: flake, target: at.path, def: def, outputs: newOutputsReader(ctx, at, flake)})
		}
	}
	add(doc, names, pos)
	to, err := h.definitionIn(ctx, doc, pos)
	if err != nil {
		return nil, nil, err
	}
	if to != nil && to.Range != (protocolRange{}) {
		at, file := doc, names
		if to.URI != doc.uri {
			if at, err = h.document(ctx, to.URI); err != nil {
				return nil, nil, err
			}
			if at != nil {
				if file, err = at.file.Scopes(ctx); err != nil {
					return nil, nil, err
				}
			}
		}
		if at != nil {
			add(at, file, syntax.Position(to.Range.End))
		}
	}
	with, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, nil, err
	}
	place, passed, _ := h.passedAt(ctx, doc, with, pos)
	if argument, ok := argumentAt(doc, names, pos); ok {
		if place.found {
			argument.from = &use{path: place.path, r: place.r}
		}
		searches = append(searches, argument)
	} else if place.found && len(passed.Path) > 0 {
		at, err := h.document(ctx, place.location(doc).URI)
		if err != nil {
			return nil, nil, err
		}
		if at != nil {
			file, err := at.file.Scopes(ctx)
			if err != nil {
				return nil, nil, err
			}
			add(at, file, place.r.End)
		}
	}
	if name, ok := optionAt(doc.tree, with, pos); ok {
		searches = append(searches, &optionSearch{h: h, loc: name.loc, from: use{path: doc.path, r: name.r, declares: name.declares}})
	}
	if _, ok := names.SymbolAt(pos); len(searches) > 0 || ok {
		return searches, declared, nil
	}
	// Go to definition on a path leads to the top of the file, so asking there is
	// asking about the file.
	target := ""
	if to, ok := h.importAt(doc, pos); ok && to.Exists == present {
		target = to.Path
	} else if pos == (syntax.Position{}) && names.ReferenceAt(pos) == nil {
		target = doc.path
	}
	if target != "" {
		searches = append(searches, fileSearch{target})
		declared = append(declared, Location{URI: address(doc.snap, target).URI})
	}
	return searches, declared, nil
}

// searchFiles puts every search to every Nix file of the workspace, and to doc. The
// answer to searches[i] is at i, sorted by file.
func searchFiles(ctx context.Context, doc *document, searches []search) ([][]use, error) {
	paths := slices.Clone(doc.state.Files)
	for path := range doc.snap.Open {
		// A new file that is not saved yet.
		if _, inside := doc.state.Rel(path); inside || path == doc.path {
			paths = append(paths, path)
		}
	}
	paths = append(paths, doc.path)
	for _, s := range searches {
		if s, ok := s.(*attrSearch); ok {
			paths = append(paths, s.target)
		}
	}
	slices.Sort(paths)
	paths = slices.DeleteFunc(slices.Compact(paths), func(path string) bool { return filepath.Ext(path) != ".nix" })

	found := make([][][]use, len(paths))
	skippable := doc.skippable(paths, searches)
	var next atomic.Int64
	var failed atomic.Pointer[error]
	var workers sync.WaitGroup
	for range min(searchWorkers, runtime.GOMAXPROCS(0), len(paths)) {
		workers.Go(func() {
			for ctx.Err() == nil && failed.Load() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				if doc.snap.Open[paths[i]] == nil && unchanged(paths[i], skippable[i]) {
					continue
				}
				uses, err := searchFile(ctx, doc, paths[i], searches)
				if err != nil {
					failed.CompareAndSwap(nil, &err)
				}
				found[i] = uses
			}
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := failed.Load(); err != nil {
		return nil, *err
	}
	all := make([][]use, len(searches))
	for _, uses := range found {
		for i := range uses {
			all[i] = append(all[i], uses[i]...)
		}
	}
	return all, nil
}

// searchFile returns the uses in one file for each search, or nil when there are none.
// A file that cannot be read has none. An error is the end of ctx.
func searchFile(ctx context.Context, doc *document, path string, searches []search) ([][]use, error) {
	var file *facts.File
	var content []byte
	open := doc.snap.Open[path]
	if open != nil {
		content = open.File.Content()
	} else {
		var err error
		if content, err = vfs.ReadRegular(path); err != nil {
			return nil, nil
		}
	}
	wanted := make([]bool, len(searches))
	for i, s := range searches {
		wanted[i] = hasNames(content, s.names()) && s.mayUse(path, content)
	}
	if !slices.Contains(wanted, true) {
		return nil, nil
	}
	if open != nil {
		file = open.File
	} else {
		leave, err := closedFiles.enter(ctx, len(content))
		if err != nil {
			return nil, err
		}
		defer leave()
		if len(content) >= largeFile {
			// Generated files with a description of every package have nearly every
			// word, and take seconds to parse.
			tokens := syntax.Lex(content)
			for i, s := range searches {
				wanted[i] = wanted[i] && codeHasNames(content, tokens, s.names())
				if s, ok := s.(*outputSearch); ok && wanted[i] {
					wanted[i] = codeSelects(content, tokens, s.def.name)
				}
			}
			if !slices.Contains(wanted, true) {
				return nil, nil
			}
		}
		file = facts.NewFile(content).In(doc.snap.Dialect)
	}
	tree, err := file.Tree(ctx)
	if err == nil {
		_, err = file.Scopes(ctx)
	}
	if err != nil {
		return nil, ctx.Err() // one bad file must not hide the others
	}
	at := &document{uri: address(doc.snap, path).URI, path: path, file: file, tree: tree, snap: doc.snap, state: doc.state}
	found := make([][]use, len(searches))
	for i, s := range searches {
		if !wanted[i] {
			continue
		}
		if found[i], err = s.find(ctx, at); err != nil {
			return nil, ctx.Err()
		}
	}
	return found, nil
}

func hasNames(content []byte, names []string) bool {
	for _, name := range names {
		if !hasName(content, name) {
			return false
		}
	}
	return true
}

// hasName reports whether content has name as a whole name. `enable` is in thousands of
// files as a part of longer ones.
func hasName(content []byte, name string) bool {
	part := func(c byte) bool {
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == '\''
	}
	if name == "" {
		return true
	}
	for at := 0; ; {
		i := bytes.Index(content[at:], []byte(name))
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(name)
		if (start == 0 || !part(content[start-1])) && (end == len(content) || !part(content[end])) {
			return true
		}
		at = start + 1
	}
}

// codeHasNames is hasNames without comments and the text of longer strings.
func codeHasNames(content []byte, tokens []syntax.Token, names []string) bool {
	missing := map[string]bool{}
	for _, name := range names {
		missing[name] = true
	}
	for _, t := range tokens {
		if len(missing) == 0 {
			break
		}
		if t.Kind == syntax.TokenIdent || t.Kind == syntax.TokenStringText {
			delete(missing, string(content[t.Start:t.End]))
		}
	}
	return len(missing) == 0
}

// codeSelects reports whether the code has `a.name` or `inherit (a) name`.
func codeSelects(content []byte, tokens []syntax.Token, name string) bool {
	text := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(content[tokens[i].Start:tokens[i].End])
	}
	inherits := false
	for i, t := range tokens {
		switch {
		case t.Kind == syntax.TokenIdent && text(i) == "inherit":
			inherits = text(i+1) == "("
		case t.Kind == syntax.TokenPunct && text(i) == ";":
			inherits = false
		case t.Kind != syntax.TokenIdent && t.Kind != syntax.TokenStringText || text(i) != name:
		case inherits, text(i-1) == ".", t.Kind == syntax.TokenStringText && text(i-2) == ".":
			return true
		}
	}
	return false
}

func located(snap *Snapshot, uses []use) []Location {
	locations := make([]Location, len(uses))
	for i, u := range uses {
		locations[i] = Location{URI: address(snap, u.path).URI, Range: toProtocolRange(u.r)}
	}
	return locations
}

func sortUses(uses []use) {
	slices.SortStableFunc(uses, func(a, b use) int {
		switch {
		case a.path != b.path:
			return strings.Compare(a.path, b.path)
		case positionLess(a.r.Start, b.r.Start):
			return -1
		case positionLess(b.r.Start, a.r.Start):
			return 1
		}
		return 0
	})
}
