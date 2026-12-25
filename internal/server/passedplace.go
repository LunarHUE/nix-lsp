package server

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedplace.go finds where the callers of a file give a parameter its value. passed.go
// says what the value is, which is known less often.

// passedPlace is the name that a caller gives a value to. found is false if not all
// callers are known, or if they do not agree.
type passedPlace struct {
	found bool
	path  string
	r     syntax.Range
	value string   // the source of the value, as markdown
	names []string // of the value, if it is a set

	through     []string // see passedAnswer
	reads       []string // the files that an import led to
	overridable bool
	short       bool // the way got too long
}

// place returns where the parameter p of the file target gets its value.
func (s *passedSearch) place(target string, p scopes.Parameter, way trail) passedPlace {
	q := passedQuestion{target, p.Args, joinNames(p.Path)}
	if slices.Contains(way, q) {
		return passedPlace{}
	}
	kept := &s.h.passed
	kept.mu.Lock()
	version := kept.follow(s.doc.snap, s.h.own.places.Load())
	place, known := kept.places[q]
	kept.mu.Unlock()
	if known {
		return place
	}
	if len(way) >= maxImportHops {
		return passedPlace{short: true}
	}
	place = s.findPlace(q, p, append(slices.Clip(way), q))
	if s.ctx.Err() != nil || place.short {
		return place
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if kept.version == version {
		kept.places[q] = place
	}
	return place
}

func (s *passedSearch) findPlace(q passedQuestion, p scopes.Parameter, way trail) passedPlace {
	all := passedPlace{through: []string{q.target}}
	list := s.callersOf(q.target)
	if !list.known || len(list.calls) == 0 {
		return all
	}
	for _, c := range list.calls {
		all.overridable = all.overridable || c.packaged
	}
	if all.overridable && len(p.Path) > 0 && s.overridden(p.Path[0]) {
		return all
	}
	for i, c := range list.calls {
		place := s.placeIn(c, q.target, p, way)
		all.through, all.reads = append(all.through, place.through...), append(all.reads, place.reads...)
		all.overridable, all.short = all.overridable || place.overridable, all.short || place.short
		if !place.found || i > 0 && (place.path != all.path || place.r != all.r) {
			all.found = false
			return all
		}
		all.found, all.path, all.r, all.value, all.names = true, place.path, place.r, place.value, place.names
	}
	return all
}

// placeIn returns where one call has the value.
func (s *passedSearch) placeIn(c knownCall, target string, p scopes.Parameter, way trail) (place passedPlace) {
	in, calls, names := s.callsOf(c, target)
	if in == nil || p.Args >= len(calls[c.index].arguments) {
		return place
	}
	argument := calls[c.index].arguments[p.Args]
	at, ok := names.ResolveArgument(argument, p.Path)
	if !ok {
		return place
	}
	var further passedPlace
	switch {
	case at.Passed != nil:
		further = s.place(c.path, *at.Passed, way)
	case at.Import.Kind == scopes.OriginImport:
		further = s.importedPlace(c.path, at.Import)
	}
	if !at.Here {
		return further
	}
	place = passedPlace{found: true, path: c.path, r: at.Range, names: at.Names}
	if further.found {
		place.names = further.names
	}
	place.through, place.reads, place.overridable, place.short = further.through, further.reads, further.overridable, further.short
	if argument = syntax.Unwrap(argument); len(p.Path) == 0 && argument.Range() == at.Range {
		place.value = valueFence("", argument)
	} else {
		place.value = definedValue(names, at.Range)
	}
	return place
}

// definedValue returns the source of the value of the name at r.
func definedValue(names *scopes.File, r syntax.Range) string {
	symbol, ok := names.SymbolAt(r.End)
	if !ok || symbol.Definition() == nil {
		return ""
	}
	b := symbol.Definition()
	if paths := dottedDefinitions(b); paths != "" {
		return nixFence(paths)
	}
	if b.Value.IsZero() || b.Kind == scopes.FormalParam { // the default of a formal is not what it is
		return ""
	}
	return valueFence(b.Name, b.Value)
}

// importedPlace follows an import in the file at path.
func (s *passedSearch) importedPlace(path string, o scopes.Origin) (place passedPlace) {
	target := scopes.Target{Import: o}
	for range maxImportHops {
		file := (*scopes.File)(nil)
		if path, file = s.h.imported(s.ctx, s.doc.snap, path, target.Import.Expr); file == nil {
			return passedPlace{reads: place.reads}
		}
		place.reads = append(place.reads, path)
		rest := target.Import.Rest
		var ok bool
		if target, ok = file.ResolveTop(rest, scopes.AllArgs); target.Import.Kind == scopes.OriginImport && ok {
			continue
		}
		value := file.TopOrigin(rest, scopes.AllArgs)
		place.names = value.Names()
		if len(rest) == 0 {
			place.found = len(place.names) > 0 // only the names count here
			return place
		}
		place.found, place.path, place.r = ok, path, target.Range
		if ok {
			place.value = definedValue(file, target.Range)
		}
		return place
	}
	return passedPlace{reads: place.reads}
}

// passedAt returns the place that gives the name at pos its value, with that name.
func (h *Handler) passedAt(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) (place passedPlace, p scopes.Parameter, r syntax.Range) {
	if !doc.isNix() || doc.isFlake() {
		return place, p, r
	}
	symbol, isSymbol := file.SymbolAt(pos)
	var b *scopes.Binding
	if isSymbol {
		b, r = symbol.Definition(), symbol.Range()
	}
	name, ok := scopes.NameAt(doc.tree, pos)
	if ok && (len(name.Path) > 0 || b != nil && b.Kind == scopes.InheritEntry) {
		p, ok = file.ParameterAt(name.Base, name.Path...)
		r = name.Range
	} else if ok = b != nil; ok {
		p, ok = file.ParameterNamed(b)
	}
	if !ok {
		return place, p, r
	}
	return h.passedSearch(ctx, doc).place(doc.path, p, nil), p, r
}

// passedHover adds to the hover of a name what the callers of the file pass for it.
func (h *Handler) passedHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position, hover *Hover) *Hover {
	place, p, r := h.passedAt(ctx, doc, file, pos)
	if !place.found {
		return hover
	}
	if hover == nil {
		if len(p.Path) == 0 {
			return nil
		}
		hover = wrapValueHover(valueHoverHeader(p.Path[len(p.Path)-1], bindingKindLabel(scopes.AttrBinding)), r)
	}
	from, inside := doc.state.Rel(place.path)
	if !inside {
		from = filepath.Base(place.path)
	}
	hover.Contents.Value += "\n\nPassed by `" + filepath.ToSlash(from) + "`"
	if place.value != "" {
		hover.Contents.Value += "\n\n" + place.value
	}
	return hover
}

func (h *Handler) passedDefinition(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	file, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	place, _, _ := h.passedAt(ctx, doc, file, pos)
	if !place.found {
		return nil, ctx.Err()
	}
	return place.location(doc), nil
}

func (p *passedPlace) location(doc *document) *Location {
	return &Location{URI: address(doc.snap, p.path).URI, Range: toProtocolRange(p.r)}
}

// passedNames returns the names in the set that the callers of doc pass for p.
func (h *Handler) passedNames(ctx context.Context, doc *document, p scopes.Parameter) []string {
	if doc.isFlake() {
		return nil
	}
	if place := h.passedSearch(ctx, doc).place(doc.path, p, nil); place.found {
		return place.names
	}
	return nil
}
