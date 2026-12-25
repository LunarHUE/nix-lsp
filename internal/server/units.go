package server

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// units.go links the strings that name a systemd unit, such as "nginx.service", to the
// places that define it. The goroutine of ownoptions.go keeps the units of all files,
// from the first question about one. Requests take open files as they are now.

// askUnits starts reading the units of the workspace, if nothing did so yet.
func (h *Handler) askUnits() {
	h.ownOptionsNow()
	own := &h.own
	own.mu.Lock()
	defer own.mu.Unlock()
	if !own.unitsAsked {
		own.unitsAsked, own.unitsDue = true, true
		h.startOwnOptions()
	}
}

// units returns the units of the workspace, or nil while nobody read them.
func (h *Handler) units() *units.Index {
	h.askUnits()
	if view := h.session.Snapshot().Own; view != nil {
		return view.units
	}
	return nil
}

// waitUnits is units, and waits for the first index. It is nil if there is no
// workspace yet.
func (h *Handler) waitUnits(ctx context.Context) (*units.Index, error) {
	for {
		h.askUnits()
		h.own.mu.Lock()
		idle, running := h.own.idle, h.own.running
		h.own.mu.Unlock()
		if index := h.units(); index != nil || !running {
			return index, nil
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// namesUnits reports whether an open file has the name of a unit. A question about it is
// likely then.
func namesUnits(ctx context.Context, doc *Document) bool {
	file, err := doc.File.Units(ctx)
	return err == nil && len(file.Refs) > 0
}

// readUnits brings the units of the files up to date: for the files that changed, or
// for all of them if full is set. It returns nil if nothing changed that an index shows.
// The places in open files may be old, as requests do not take them from the index.
func (p *ownPass) readUnits(old map[string]*units.File, stale map[string]bool, full bool, names *symbols.Index) map[string]*units.File {
	paths := slices.Collect(maps.Keys(stale))
	now := map[string]*units.File{}
	if full {
		paths = p.unitFiles(names)
	} else {
		maps.Copy(now, old)
	}
	changed := full
	p.each(paths, func(path string) {
		var found *units.File
		if p.has(path) {
			found = p.unitsOf(path)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		before := old[path]
		switch {
		case found == nil && before == nil:
		case found == nil:
			delete(now, path)
			changed = true
		case before != nil && (reflect.DeepEqual(before, found) || p.snap.Open[path] != nil && found.Same(before)):
			now[path] = before
		default:
			now[path] = found
			changed = true
		}
	})
	if !changed {
		return nil
	}
	return now
}

// unitsOf returns the units in a file, or nil if it has nothing to tell.
func (p *ownPass) unitsOf(path string) *units.File {
	file, leave := p.read(path)
	if file == nil {
		return nil
	}
	defer leave()
	found, err := file.Units(p.ctx)
	if err != nil || len(found.Defs)+len(found.Refs)+len(found.Open) == 0 {
		return nil
	}
	return found
}

// unitFiles lists the files to read. In a nixpkgs in the workspace, whose files are not
// read for anything else, those without the word systemd are left out.
func (p *ownPass) unitFiles(names *symbols.Index) []string {
	paths := p.workspaceFiles()
	known := make(map[string]bool, len(paths))
	for _, path := range paths {
		known[path] = true
	}
	var more []string
	for _, path := range p.snap.Disk.Files {
		if !known[path] {
			more = append(more, path)
		}
	}
	if len(more) == 0 || names == nil {
		return append(paths, more...)
	}
	word := symbols.NameWord("systemd")
	stamps := names.Reject(more, func(_ string, words symbols.Words) bool { return words.Has(word) })
	for i, path := range more {
		if !unchanged(path, stamps[i]) {
			paths = append(paths, path)
		}
	}
	return paths
}

// sameFlake says which files belong to the same flake as path.
func sameFlake(disk *project.State, path string) func(other string) bool {
	flake := ""
	if disk != nil {
		flake = disk.FlakeOf(path).Dir
	}
	return func(other string) bool { return disk != nil && disk.FlakeOf(other).Dir == flake }
}

// unitPlace is a definition or a use of a unit in a file.
type unitPlace struct {
	path string
	def  *units.Def
	ref  *units.Ref
}

func (u unitPlace) location(snap *Snapshot) Location {
	r := syntax.Range{}
	if u.def != nil {
		r = u.def.Range
	} else {
		r = u.ref.Range
	}
	return Location{URI: address(snap, u.path).URI, Range: toProtocolRange(r)}
}

// eachUnitFile calls f for those of paths that are closed, and for every open file.
func eachUnitFile(ctx context.Context, doc *document, index *units.Index, paths []string, f func(path string, file *units.File)) error {
	open := map[string]*facts.File{doc.path: doc.file}
	for path, d := range doc.snap.Open {
		open[path] = d.File
	}
	for _, path := range paths {
		if file := index.File(path); file != nil && open[path] == nil {
			f(path, file)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(open)) {
		file, err := open[path].Units(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue // one bad file must not hide the others
		}
		f(path, file)
	}
	return ctx.Err()
}

// unitDefinitions returns the definitions of the unit that r names, the most telling
// ones first. If the same manager has the unit, those of others do not count. index
// may be nil.
func unitDefinitions(ctx context.Context, doc *document, index *units.Index, r *units.Ref) ([]unitPlace, error) {
	var paths []string
	if index != nil {
		paths = index.Defining(r.Text)
	}
	var found []unitPlace
	template := units.Template(r.Text)
	err := eachUnitFile(ctx, doc, index, paths, func(path string, file *units.File) {
		for i := range file.Defs {
			if d := &file.Defs[i]; !d.Again && (d.Unit() == r.Text || template != "" && d.Unit() == template) {
				found = append(found, unitPlace{path: path, def: d})
			}
		}
	})
	if err != nil {
		return nil, err
	}
	same := func(u unitPlace) bool { return u.def.Manager == r.Manager }
	if r.Option != "" && slices.ContainsFunc(found, same) {
		found = slices.DeleteFunc(found, func(u unitPlace) bool { return !same(u) })
	}
	near := sameFlake(doc.snap.Disk, doc.path)
	rank := func(u unitPlace) int {
		n := 0
		if u.def.Unit() != r.Text {
			n += 4
		}
		if !near(u.path) {
			n += 2
		}
		if u.def.Description == "" {
			n++
		}
		return n
	}
	slices.SortStableFunc(found, func(a, b unitPlace) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.path, b.path))
	})
	return found, nil
}

// unitAt returns the string at pos that names a unit, or the definition whose name is
// there.
func unitAt(ctx context.Context, doc *document, pos syntax.Position) (*units.Ref, *units.Def, error) {
	if !doc.isNix() {
		return nil, nil, nil
	}
	file, err := doc.file.Units(ctx)
	if err != nil {
		return nil, nil, ctx.Err()
	}
	for i := range file.Refs {
		if r := &file.Refs[i]; touches(r.Range, pos) {
			if _, _, ok := units.Split(r.Text); ok {
				return r, nil, nil
			}
		}
	}
	for i := range file.Defs {
		if d := &file.Defs[i]; touches(d.Range, pos) {
			return nil, d, nil
		}
	}
	return nil, nil, nil
}

// touches reports whether pos is in r or at its end.
func touches(r syntax.Range, pos syntax.Position) bool {
	return !positionLess(pos, r.Start) && !positionLess(r.End, pos)
}

// unitDefinition answers a jump from the name of a unit.
func (h *Handler) unitDefinition(ctx context.Context, doc *document, pos syntax.Position) ([]Location, error) {
	r, _, err := unitAt(ctx, doc, pos)
	if err != nil || r == nil {
		return nil, err
	}
	index, err := h.waitUnits(ctx)
	if err != nil {
		return nil, err
	}
	found, err := unitDefinitions(ctx, doc, index, r)
	var locations []Location
	for _, u := range found {
		locations = append(locations, u.location(doc.snap))
	}
	return locations, err
}

// unitReferences returns the strings that name the unit at pos, and its definitions
// if they are wanted.
func (h *Handler) unitReferences(ctx context.Context, doc *document, pos syntax.Position, definitions bool) ([]Location, error) {
	r, d, err := unitAt(ctx, doc, pos)
	if err != nil || r == nil && d == nil {
		return nil, err
	}
	index, err := h.waitUnits(ctx)
	if err != nil {
		return nil, err
	}
	if d != nil {
		r = &units.Ref{Text: d.Unit(), Option: "after", Manager: d.Manager}
	}
	defs, err := unitDefinitions(ctx, doc, index, r)
	if err != nil || len(defs) == 0 && r.Option == "" {
		return nil, err
	}
	unit := r.Text
	managers := map[units.Manager]bool{}
	for _, u := range defs {
		managers[u.def.Manager] = true
	}
	if len(defs) > 0 {
		unit = defs[0].def.Unit()
	}
	var paths []string
	if index != nil {
		paths = index.Naming(unit)
	}
	elsewhere := map[units.Manager]bool{} // whether another manager has a unit of this name
	for m := units.System; m <= units.Initrd; m++ {
		if others, err := unitDefinitions(ctx, doc, index, &units.Ref{Text: unit, Option: "after", Manager: m}); err != nil {
			return nil, err
		} else if len(others) > 0 && others[0].def.Manager == m && !managers[m] {
			elsewhere[m] = true
		}
	}
	var found []unitPlace
	if definitions {
		for _, u := range defs {
			if u.def.Unit() == unit {
				found = append(found, u)
			}
		}
	}
	err = eachUnitFile(ctx, doc, index, paths, func(path string, file *units.File) {
		for i := range file.Refs {
			if r := &file.Refs[i]; units.Names(r.Text, unit) && (r.Option == "" || !elsewhere[r.Manager]) {
				found = append(found, unitPlace{path: path, ref: r})
			}
		}
	})
	slices.SortStableFunc(found, func(a, b unitPlace) int { return strings.Compare(a.path, b.path) })
	var locations []Location
	for _, u := range found {
		locations = append(locations, u.location(doc.snap))
	}
	return locations, err
}

// withoutUnits drops from locations the attributes whose name is one of the units, as
// `systemd.services.a` and its last name are the same definition.
func withoutUnits(locations, found []Location) []Location {
	return slices.DeleteFunc(locations, func(l Location) bool {
		return slices.ContainsFunc(found, func(u Location) bool {
			return l.URI == u.URI && l.Range.End == u.Range.End && l.Range.Start.Line == u.Range.Start.Line && l.Range.Start.Character < u.Range.Start.Character
		})
	})
}

// maxUnitPlaces is how many definitions a hover lists.
const maxUnitPlaces = 5

// unitHover describes the unit that the string at pos names, if the workspace defines
// it.
func (h *Handler) unitHover(ctx context.Context, doc *document, pos syntax.Position) *Hover {
	r, _, err := unitAt(ctx, doc, pos)
	if err != nil || r == nil {
		return nil
	}
	found, err := unitDefinitions(ctx, doc, h.units(), r)
	if err != nil || len(found) == 0 {
		return nil
	}
	first := found[0].def
	text := "**" + plainLine(first.Unit()) + "**"
	if first.Manager != units.System {
		text += " (" + first.Manager.String() + " unit)"
	}
	if first.Description != "" {
		text += "\n\n" + plainLine(shorten(first.Description, 300))
	}
	text += "\n\nDefined in "
	for i, u := range found[:min(len(found), maxUnitPlaces)] {
		if i > 0 {
			text += ", "
		}
		text += doc.snap.lineLink(u.path, u.def.Range.Start.Line+1)
	}
	if more := len(found) - maxUnitPlaces; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return wrapValueHover(text, r.Range)
}

// lineLink links to a line of a file.
func (s *Snapshot) lineLink(path string, line int) string {
	name := filepath.Base(path)
	if s.Disk != nil {
		if rel, ok := s.Disk.Rel(path); ok {
			name = rel
		}
	}
	uri, err := vfs.PathToURI(path)
	if err != nil {
		return codeSpan(name)
	}
	uri = strings.NewReplacer("(", "%28", ")", "%29").Replace(uri)
	return fmt.Sprintf("[%s:%d](%s#L%d)", strings.ReplaceAll(plainLine(name), "]", `\]`), line, uri, line)
}

// unitCompletion offers units in a string that names one. It returns nil elsewhere.
func (h *Handler) unitCompletion(ctx context.Context, doc *document, pos syntax.Position) *CompletionList {
	r, here := unitSlot(ctx, doc, pos)
	if r == nil {
		return nil
	}
	kind := "" // of the units to offer, if only one makes sense
	switch r.Option {
	case "Slice":
		kind = "slice"
	case "Service":
		kind = "service"
	case "Sockets":
		kind = "socket"
	}
	starts := slices.Contains([]string{"wantedBy", "requiredBy", "upheldBy", "WantedBy", "RequiredBy", "UpheldBy"}, r.Option)
	partial := r.Text
	if n := pos.Character - r.Range.Start.Character; r.Plain && n >= 0 && n <= len(partial) {
		partial = partial[:n]
	}
	list := &CompletionList{Items: []CompletionItem{}}
	at := map[string]int{}
	add := func(unit, sort, detail string) {
		_, unitKind, _ := units.Split(unit)
		if !strings.HasPrefix(unit, partial) || kind != "" && kind != unitKind {
			return
		}
		if i, ok := at[unit]; ok {
			list.Items[i].Detail = cmp.Or(list.Items[i].Detail, detail)
			return
		}
		at[unit] = len(list.Items)
		list.Items = append(list.Items, CompletionItem{
			Label: unit, Kind: completionItemKindValue, SortText: sort, Detail: detail,
			TextEdit: &TextEditItem{Range: toProtocolRange(r.Range), NewText: syntax.EscapeString(unit)},
		})
	}
	targets := func(sort string) {
		for i, target := range units.Targets {
			add(target, fmt.Sprintf("%s%02d", sort, i), "")
		}
	}
	if starts {
		targets("0")
	}
	index := h.units()
	var paths []string
	if index != nil {
		paths = index.Paths()
	}
	err := eachUnitFile(ctx, doc, index, paths, func(path string, file *units.File) {
		if path == doc.path {
			file = here
		}
		for i := range file.Defs {
			if d := &file.Defs[i]; d.Manager == r.Manager && !(path == doc.path && d.Has(r)) {
				sort := "1"
				if starts && d.Kind == "target" {
					sort = "05"
				}
				add(d.Unit(), sort, oneLine(shorten(d.Description, 80)))
			}
		}
	})
	if err != nil {
		return nil
	}
	if !starts {
		targets("2")
	}
	if len(list.Items) == 0 {
		return nil
	}
	return list
}

// unitSlot returns the string at pos if it takes a unit, and the units of the file. In a
// half-typed file it reads what is left when the file ends at pos.
func unitSlot(ctx context.Context, doc *document, pos syntax.Position) (*units.Ref, *units.File) {
	content := doc.tree.Content()
	offset := doc.tree.OffsetAt(pos)
	before := content[bytes.LastIndexByte(content[:offset], '\n')+1 : offset]
	if bytes.Count(before, []byte(`"`))%2 == 0 || !bytes.Contains(content, []byte("systemd")) {
		return nil, nil
	}
	// An open string takes in the lines below, unless it ends at pos.
	word, _ := scopes.CompletionTreesWith(doc.tree, pos, "")
	_, trees := scopes.CompletionTreesWith(doc.tree, pos, string(content[doc.tree.OffsetAt(word.Start):offset]))
	for tree := range trees {
		var file *units.File
		if tree == doc.tree {
			var err error
			if file, err = doc.file.Units(ctx); err != nil {
				return nil, nil
			}
		} else {
			file = units.Extract(tree, scopes.AnalyzeIn(doc.snap.Dialect, tree))
		}
		for i := range file.Refs {
			if r := &file.Refs[i]; r.Option != "" && r.Range.Start.Line == r.Range.End.Line && touches(r.Range, pos) {
				return r, file
			}
		}
	}
	return nil, nil
}
