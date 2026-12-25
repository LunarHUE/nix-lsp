package server

import (
	"maps"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scriptpath"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// optionread.go gives the check for misspelled option reads what it needs from the other
// files: the options of the workspace, and whether a name is in use anywhere.

// ownView is the options of the workspace at one moment. It is immutable.
type ownView struct {
	facts  *datadiag.OwnOptions
	places *ownOptions // has nothing but the submodules
	names  map[string]bool
	units  *units.Index // the systemd units of all files, nil until something asks
}

// checkReads runs the check on the file at path. v may be nil.
func (v *ownView) checkReads(tree *syntax.Tree, file *scopes.File, nixpkgs *options.Index, path string) datadiag.OptionReads {
	if v == nil {
		return datadiag.OptionReadDiagnostics(tree, file, nixpkgs, nil, nil)
	}
	return datadiag.OptionReadDiagnostics(tree, file, nixpkgs, v.facts, func(m scopes.OptionModule) bool {
		return v.places.under(path, m) != nil
	})
}

// view returns what the goroutine knows now.
func (own *ownOptions) view() *ownView {
	parts := partsOf(own.files)
	var unread [][]string
	for _, path := range slices.Sorted(maps.Keys(own.files)) {
		if !parts[path] {
			unread = append(unread, own.files[path].result.Unread...)
		}
	}
	names := make(map[string]bool, len(own.names))
	for name, files := range own.names {
		names[name] = len(files) > 0
	}
	places := &ownOptions{}
	places.places.Store(own.places.Load())
	return &ownView{facts: datadiag.NewOwnOptions(own.index.Load(), unread, names), places: places, names: names}
}

// askOwn starts what a file with view, which is the one it was checked with, still needs
// to know. The session checks the file again when the answer is there.
func (h *Handler) askOwn(view *ownView, names []string) {
	if view == nil {
		h.ownOptionsNow()
		return
	}
	if len(names) == 0 {
		return
	}
	own := &h.own
	own.mu.Lock()
	defer own.mu.Unlock()
	if now := h.session.Snapshot().Own; now != nil { // the answer may have come meanwhile
		names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { _, known := now.names[name]; return known })
	}
	if len(names) == 0 {
		return
	}
	if own.asking == nil {
		own.asking = map[string]bool{}
	}
	for _, name := range names {
		own.asking[name] = true
	}
	h.startOwnOptions()
}

// lookForNames brings names, which has the files that use each name, up to date: for the
// files that changed, or for all of them if full is set, and for new names. It
// returns false if nothing changed that a view shows.
func (p *ownPass) lookForNames(names map[string]map[string]bool, asking, stale map[string]bool, full bool) bool {
	known := map[string]bool{}
	for name := range names {
		known[name] = true
	}
	before := map[string]bool{}
	for name, files := range names {
		before[name] = len(files) > 0
	}
	if len(known) > 0 {
		paths := slices.Collect(maps.Keys(stale))
		if full {
			paths = p.workspaceFiles()
		}
		p.lookIn(paths, names, known)
	}
	fresh := map[string]bool{}
	for name := range asking {
		if !known[name] {
			names[name], fresh[name] = map[string]bool{}, true
		}
	}
	if len(fresh) > 0 {
		p.lookIn(p.workspaceFiles(), names, fresh)
	}
	return len(fresh) > 0 || slices.ContainsFunc(slices.Collect(maps.Keys(before)), func(name string) bool {
		return before[name] != (len(names[name]) > 0)
	})
}

// lookIn notes which of wanted each of the files uses.
func (p *ownPass) lookIn(paths []string, names map[string]map[string]bool, wanted map[string]bool) {
	p.each(paths, func(path string) {
		used := p.namesIn(path, wanted)
		p.mu.Lock()
		defer p.mu.Unlock()
		for name := range wanted {
			if used[name] {
				names[name][path] = true
			} else {
				delete(names[name], path)
			}
		}
	})
}

// namesIn returns those of names that a file uses. In a file that is broken or large the
// word is enough.
func (p *ownPass) namesIn(path string, names map[string]bool) map[string]bool {
	if !p.has(path) {
		return nil
	}
	file, leave := p.readAny(path)
	if file == nil {
		return nil
	}
	defer leave()
	source := file.Content()
	found := p.answers(path, file, names)
	for name := range names {
		if _, isQuestion := scriptpath.AsQuestion(name); isQuestion {
			continue
		}
		if mentionsAny(source, map[string]bool{name: true}) {
			found[name] = true
		}
	}
	if len(found) == 0 || len(source) >= largeFile {
		return found
	}
	if tree, err := file.Tree(p.ctx); err == nil && !tree.Root().HasError() {
		used := scopes.NamesInUse(tree, found)
		for name := range found {
			if _, isQuestion := scriptpath.AsQuestion(name); isQuestion {
				used[name] = true
			}
		}
		return used
	}
	return found
}
