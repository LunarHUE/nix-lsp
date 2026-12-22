package server

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// usesimport.go has the searches that follow a file to the places that import it.

const present = imports.Present

// leads reports whether a path literal in source is the file or folder target. A
// folder stands for its default.nix. Symbolic links are not followed.
func leads(source, literal, target string) bool {
	path := filepath.Join(filepath.Dir(source), filepath.FromSlash(literal))
	return path == target || filepath.Base(target) == "default.nix" && path == filepath.Dir(target)
}

// mayLead reports whether the text of source has a path to target. It splits the text
// into tokens only when it has the name of target, since most files do not.
func mayLead(source string, content []byte, target string) bool {
	named := func(path string) bool {
		if bytes.Contains(content, []byte(filepath.Base(path))) {
			return true
		}
		// From inside a folder, dots are enough: `./.` or `../..`.
		rel, err := filepath.Rel(path, filepath.Dir(source))
		return err == nil && filepath.IsLocal(rel) && bytes.Contains(content, []byte("./"))
	}
	if !named(target) && !(filepath.Base(target) == "default.nix" && named(filepath.Dir(target))) {
		return false
	}
	return slices.ContainsFunc(syntax.Lex(content), func(t syntax.Token) bool {
		return t.Kind == syntax.TokenPath && leads(source, string(content[t.Start:t.End]), target)
	})
}

// leading returns where refs in source lead to target.
func leading(refs []imports.Ref, source, target string) []syntax.Range {
	var ranges []syntax.Range
	for _, ref := range refs {
		if leads(source, ref.Literal, target) {
			ranges = append(ranges, ref.Range)
		}
	}
	return ranges
}

// fileSearch finds the paths that lead to a file or folder.
type fileSearch struct{ target string }

func (s fileSearch) names() []string { return nil }

func (s fileSearch) mayUse(path string, content []byte) bool { return mayLead(path, content, s.target) }

func (s fileSearch) find(_ context.Context, doc *document) ([]use, error) {
	return usesAt(doc, leading(imports.AllRefs(doc.tree), doc.path, s.target)), nil
}

func usesAt(doc *document, ranges []syntax.Range) []use {
	uses := make([]use, len(ranges))
	for i, r := range ranges {
		uses[i] = use{path: doc.path, r: r}
	}
	return uses
}

// attrDefinition is the name that defines an attribute of a set.
type attrDefinition struct {
	name string
	// r is what go to definition answers: the whole `a.b` for the b in `a.b = 1;`.
	r syntax.Range
	// path leads to the attribute from the value of the file. It is nil when no
	// other file can reach it.
	path []string
}

// attrDefinitionAt returns the attribute that the name at pos defines.
func attrDefinitionAt(tree *syntax.Tree, pos syntax.Position) (attrDefinition, bool) {
	var entry syntax.Node
	index, offset := -1, tree.OffsetAt(pos)
	tree.Walk(func(n syntax.Node) bool {
		if offset < n.StartByte() || n.EndByte() < offset {
			return false
		}
		field := "attrs"
		switch n.Kind() {
		case "binding":
			field = "attrpath"
		case "inherit", "inherit_from":
		case "interpolation":
			index = -1 // a name in here is not the name around it
			return true
		default:
			return true
		}
		if i := syntax.AttrPathOf(n.ChildByFieldName(field)).IndexAt(pos); i >= 0 {
			entry, index = n, i
		}
		return true
	})
	if index < 0 {
		return attrDefinition{}, false
	}
	set := entry.Parent().Parent()
	if set.Kind() != "attrset_expression" && set.Kind() != "rec_attrset_expression" {
		return attrDefinition{}, false
	}
	var def attrDefinition
	if entry.Kind() == "binding" {
		attrpath := entry.ChildByFieldName("attrpath")
		names, ok := syntax.StaticPath(attrpath)
		if !ok || index != len(names)-1 {
			return attrDefinition{}, false
		}
		def = attrDefinition{name: names[index], r: attrpath.Range(), path: names}
	} else {
		attr := syntax.AttrPathOf(entry.ChildByFieldName("attrs"))[index]
		name, ok := attr.Static()
		if !ok {
			return attrDefinition{}, false
		}
		def = attrDefinition{name: name, r: attr.Range(), path: []string{name}}
	}
	if def.name == "" {
		return attrDefinition{}, false
	}
	def.path = pathFromTop(set, def.path)
	// The set can be out of reach, or an earlier definition can win.
	if r, ok := scopes.ResolveAttrPath(tree, def.path); !ok || r != def.r {
		def.path = nil
	}
	return def, true
}

// pathFromTop puts the names of the sets around set before path.
func pathFromTop(set syntax.Node, path []string) []string {
	for n := set.Parent(); !n.IsZero(); n = n.Parent() {
		if n.Kind() != "binding" {
			continue // ResolveAttrPath judges everything else
		}
		names, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
		if !ok {
			return nil
		}
		path = slices.Concat(names, path)
	}
	return path
}

// attrSearch finds the selections of an attribute from the file that defines it.
type attrSearch struct {
	h      *Handler
	target string
	at     Location
	def    attrDefinition
}

func (s *attrSearch) names() []string { return []string{s.def.name} }

func (s *attrSearch) mayUse(path string, content []byte) bool {
	return path == s.target || s.def.path != nil && mayLead(path, content, s.target)
}

// find asks go to definition about every name that could be a use, so that both
// directions agree. The checks before that only save time.
func (s *attrSearch) find(ctx context.Context, doc *document) ([]use, error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	refs, err := doc.file.Refs(ctx)
	if err != nil {
		return nil, err
	}
	own := doc.path == s.target
	sources := leading(refs, doc.path, s.target)
	if own {
		sources = append(sources, s.def.r)
	}
	if len(sources) == 0 {
		return nil, nil
	}
	var candidates []syntax.Range
	add := func(base syntax.Node, path []string, at syntax.AttrName) {
		if path[len(path)-1] != s.def.name || !own && !slices.Equal(path, s.def.path) {
			return
		}
		base = localValue(names, unwrapParens(base))
		if slices.ContainsFunc(sources, func(r syntax.Range) bool { return rangeInside(r, base.Range()) }) {
			candidates = append(candidates, at.Range())
		}
	}
	doc.tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "select_expression":
			base, path := n.ChildByFieldName("expression"), []string(nil)
			for _, segment := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
				name, ok := segment.Static()
				if !ok {
					break
				}
				path = append(path, name)
				add(base, path, segment)
			}
		case "inherit_from":
			for _, attr := range syntax.AttrPathOf(n.ChildByFieldName("attrs")) {
				if name, ok := attr.Static(); ok {
					add(n.ChildByFieldName("expression"), []string{name}, attr)
				}
			}
		}
		return true
	})
	var uses []use
	if symbol, ok := names.SymbolAt(s.def.r.End); ok && own {
		// In a rec set the name is a variable too.
		if b := symbol.Definition(); b != nil && b.Kind == scopes.RecAttr {
			for _, l := range referencesAt(names, doc.uri, s.def.r.End, false) {
				uses = append(uses, use{path: doc.path, r: syntax.Range{Start: syntax.Position(l.Range.Start), End: syntax.Position(l.Range.End)}})
			}
		}
	}
	for _, r := range candidates {
		to, err := s.h.staticDefinition(ctx, doc, r.Start)
		if err != nil {
			return nil, err
		}
		if to != nil && *to == s.at && r != s.def.r {
			uses = append(uses, use{path: doc.path, r: r})
		}
	}
	return uses, nil
}

// localValue returns the value of a name that let or rec defines, and any other node
// as it is.
func localValue(names *scopes.File, node syntax.Node) syntax.Node {
	if node.Kind() != "variable_expression" {
		return node
	}
	ref := names.ReferenceAt(node.Range().Start)
	if ref == nil || ref.Target == nil || ref.Target.Dotted || ref.Target.Value.IsZero() ||
		ref.Target.Kind != scopes.LetBinding && ref.Target.Kind != scopes.RecAttr {
		return node
	}
	return ref.Target.Value
}

// staticDefinition is go to definition as far as the code of the workspace tells,
// without evaluation and nixpkgs.
func (h *Handler) staticDefinition(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	inherited, err := inheritedDefinition(ctx, doc, pos)
	if inherited != nil || err != nil {
		return inherited, err
	}
	return h.definitionIn(ctx, doc, pos)
}

// inheritedDefinition follows `inherit (lib) foo;` where lib is a local name for an
// import. definitionIn knows only an import written inside the parentheses.
func inheritedDefinition(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	source, wanted, ok := inheritFromTargetAt(doc.tree, pos)
	if !ok || unwrapParens(source).Kind() != "variable_expression" {
		return nil, nil
	}
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	refs, err := doc.file.Refs(ctx)
	if err != nil {
		return nil, err
	}
	value := localValue(names, unwrapParens(source))
	refs = slices.DeleteFunc(slices.Clone(refs), func(ref imports.Ref) bool { return !rangeInside(ref.Range, value.Range()) })
	if len(refs) != 1 {
		if len(refs) == 0 && value.Kind() != "variable_expression" {
			if r, ok := scopes.ResolveInValue(value, wanted); ok {
				return &Location{URI: doc.uri, Range: toProtocolRange(r)}, nil
			}
		}
		return nil, nil
	}
	target := imports.Import{Ref: refs[0], Target: imports.Target{
		Path: filepath.Join(filepath.Dir(doc.path), filepath.FromSlash(refs[0].Literal)), Exists: present,
	}}
	if location, err := crossFileAttr(ctx, doc.snap, target, wanted); location != nil || err != nil {
		return location, err
	}
	target.Path = filepath.Join(target.Path, "default.nix")
	return crossFileAttr(ctx, doc.snap, target, wanted)
}

// argumentSearch finds the calls that pass an argument by name to the function that a
// file is.
type argumentSearch struct {
	target, name string
	args         int // the arguments that the file takes before the one with name
}

// argumentAt returns the search for the argument at pos, if callers pass it by name.
func argumentAt(doc *document, names *scopes.File, pos syntax.Position) (*argumentSearch, bool) {
	symbol, ok := names.SymbolAt(pos)
	if !ok {
		return nil, false
	}
	b := symbol.Definition()
	if b == nil || b.Kind != scopes.FormalParam {
		return nil, false
	}
	n := syntax.Unwrap(doc.tree.Body())
	for args := 0; n.Kind() == "function_expression"; args++ {
		if n.Range() == b.DefScope.Range {
			return &argumentSearch{doc.path, b.Name, args}, true
		}
		n = syntax.Unwrap(n.ChildByFieldName("body"))
	}
	return nil, false
}

func (s *argumentSearch) names() []string { return []string{s.name} }

func (s *argumentSearch) mayUse(path string, content []byte) bool {
	return mayLead(path, content, s.target)
}

func (s *argumentSearch) find(ctx context.Context, doc *document) ([]use, error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	var ranges []syntax.Range
	doc.tree.Walk(func(n syntax.Node) bool {
		function, argument, ok := syntax.Application(n)
		if !ok {
			return true
		}
		if at, ok := passed(names, argument, s.name); ok && s.calls(doc.path, names, function) {
			ranges = append(ranges, at)
		}
		return true
	})
	return usesAt(doc, ranges), nil
}

// calls reports whether function is the one that takes the argument.
func (s *argumentSearch) calls(source string, names *scopes.File, function syntax.Node) bool {
	leads := func(path syntax.Node) bool {
		ref, ok := imports.RefOf(path)
		return ok && leads(source, ref.Literal, s.target)
	}
	o := names.Origin(function)
	if o.Kind == scopes.OriginImport {
		return len(o.Rest) == 0 && o.Args == s.args && leads(o.Expr)
	}
	// A package set that the file gets from outside, as in `final.callPackage`.
	loader, path, ok := syntax.Application(syntax.Unwrap(function))
	return ok && s.args == 0 && o.Kind == scopes.OriginUnknown && leads(path) &&
		(loader.Text() == "callPackage" || strings.HasSuffix(loader.Text(), ".callPackage"))
}

// passed returns where the set that argument is has name. In `a // b` b wins.
func passed(names *scopes.File, argument syntax.Node, name string) (syntax.Range, bool) {
	argument = localValue(names, syntax.Unwrap(argument))
	argument = syntax.Unwrap(argument)
	if argument.Kind() == "binary_expression" && argument.ChildByFieldName("operator").Text() == "//" {
		if at, ok := passed(names, argument.ChildByFieldName("right"), name); ok {
			return at, true
		}
		return passed(names, argument.ChildByFieldName("left"), name)
	}
	if k := argument.Kind(); k != "attrset_expression" && k != "rec_attrset_expression" {
		return syntax.Range{}, false
	}
	for _, entry := range argument.Entries() {
		attrs := syntax.AttrPathOf(entry.ChildByFieldName("attrs"))
		if entry.Kind() == "binding" {
			attrs = syntax.AttrPathOf(entry.ChildByFieldName("attrpath"))[:1]
		}
		for _, attr := range attrs {
			if got, ok := attr.Static(); ok && got == name {
				return attr.Range(), true
			}
		}
	}
	return syntax.Range{}, false
}

// outputSearch finds the uses of a flake output from its definition. It asks where
// each `self.a.b` that ends in the right name leads.
type outputSearch struct {
	from          *document // where the definition is
	flake, target string
	def           attrDefinition

	mu      sync.Mutex // guards what is below, which every file shares
	open    outputs.Open
	reached map[string]bool // by the path of an output
}

func (s *outputSearch) names() []string { return []string{s.def.name} }

func (s *outputSearch) mayUse(path string, content []byte) bool {
	if !namesFlake(content) {
		return false
	}
	flake, ok := closestFlake(s.from, path)
	return ok && flake == s.flake
}

func (s *outputSearch) find(ctx context.Context, doc *document) ([]use, error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	var ranges []syntax.Range
	for _, ref := range outputs.References(doc.tree, names) {
		for i, name := range ref.Path {
			if name == s.def.name && !slices.Contains(ranges, ref.Ranges[i]) && s.reaches(ref.Path[:i+1]) {
				ranges = append(ranges, ref.Ranges[i])
			}
		}
	}
	return usesAt(doc, ranges), ctx.Err()
}

func (s *outputSearch) reaches(path []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.Join(path, "\x00")
	reached, known := s.reached[key]
	if !known {
		reached = slices.ContainsFunc(outputs.Locate(s.flake, path, s.open), func(l outputs.Location) bool {
			return l.Path == s.target && l.Range.End == s.def.r.End
		})
		s.reached[key] = reached
	}
	return reached
}
