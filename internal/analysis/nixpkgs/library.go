package nixpkgs

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	libDefault = "lib/default.nix"
	// maxTree is the longest library file that gets a syntax tree. Longer ones are
	// data, such as the list of maintainers.
	maxTree = 256 << 10
	// maxSteps bounds the inherits and imports one name may go through.
	maxSteps = 16
)

// Library returns where the attribute path under lib is defined. It follows the
// inherits in lib/default.nix to the definition; for a name of Nix itself, such as
// lib.head, that ends at the inherit.
func (s *Source) Library(path []string) (file string, r syntax.Range, ok bool) {
	return s.library(path, maxSteps)
}

func (s *Source) library(path []string, steps int) (string, syntax.Range, bool) {
	if len(path) == 0 || steps == 0 {
		return "", syntax.Range{}, false
	}
	file, src, ok := s.read(libDefault)
	if !ok {
		return "", syntax.Range{}, false
	}
	e, at, ok := find(src, mainSet(src), path[0])
	if !ok {
		return s.flakeLibrary(path)
	}
	value := e.value(src)
	if e.isInherit(src) {
		if from := selection(value); len(from) > 1 && (from[0] == "self" || from[0] == "lib") {
			if file, r, ok := s.library(slices.Concat(from[1:], path), steps-1); ok {
				return file, r, true
			}
		}
	} else if target, ok := s.resolve(file, called(value)); ok {
		return s.member(target, path[1:], steps-1)
	}
	if len(path) > 1 {
		return "", syntax.Range{}, false
	}
	return file, rangeOf(src, at), true
}

// member finds path in the value of a library file, after the file's function is
// applied. An empty path is the file itself.
func (s *Source) member(name string, path []string, steps int) (string, syntax.Range, bool) {
	if len(path) == 0 {
		return s.whole(name)
	}
	if file, r, ok := s.written(name, path, steps); ok {
		return file, r, true
	}
	file, src, ok := s.read(name)
	if !ok {
		return "", syntax.Range{}, false
	}
	// A file such as the list of licenses computes its value from one large set.
	if _, at, ok := find(src, mainSet(src), path[0]); ok && len(path) == 1 {
		return file, rangeOf(src, at), true
	}
	return "", syntax.Range{}, false
}

// written is member for a value that the file spells out.
func (s *Source) written(name string, path []string, steps int) (string, syntax.Range, bool) {
	if steps == 0 {
		return "", syntax.Range{}, false
	}
	file, src, ok := s.read(name)
	if !ok || len(src) > maxTree {
		return "", syntax.Range{}, false
	}
	tree, err := syntax.Parse(src)
	if err != nil {
		return "", syntax.Range{}, false
	}
	return libFile{s, file, tree, scopes.Analyze(tree)}.find(tree.Body(), path, steps)
}

// flakeLibrary finds the few names that only the flake of nixpkgs adds to lib, such
// as nixosSystem. Its flake.nix has them in `lib = lib.extend (final: prev: { ... })`.
func (s *Source) flakeLibrary(path []string) (string, syntax.Range, bool) {
	file, src, ok := s.read("flake.nix")
	if !ok || len(path) != 1 || len(src) > maxTree {
		return "", syntax.Range{}, false
	}
	tree, err := syntax.Parse(src)
	if err != nil {
		return "", syntax.Range{}, false
	}
	names := scopes.Analyze(tree)
	var at syntax.Range
	found := false
	tree.Walk(func(n syntax.Node) bool {
		function, extension, ok := syntax.Application(n)
		if ok && slices.Equal(selection(function), []string{"lib", "extend"}) {
			target, known := names.ResolveApplied(extension, path, scopes.AllArgs)
			at, found = target.Range, known && target.Import.Kind == scopes.OriginUnknown
		}
		return !found
	})
	return file, at, found
}

// libFile is a parsed library file, held for one question.
type libFile struct {
	source *Source
	file   string
	tree   *syntax.Tree
	names  *scopes.File
}

// find returns the definition of path in the value of expr. In `a // b` the right
// side wins.
func (l libFile) find(expr syntax.Node, path []string, steps int) (string, syntax.Range, bool) {
	if steps == 0 {
		return "", syntax.Range{}, false
	}
	expr = syntax.Unwrap(expr)
	for expr.Kind() == "function_expression" {
		expr = syntax.Unwrap(expr.ChildByFieldName("body"))
	}
	if expr.Kind() == "binary_expression" && expr.ChildByFieldName("operator").Text() == "//" {
		if file, r, ok := l.find(expr.ChildByFieldName("right"), path, steps-1); ok {
			return file, r, true
		}
		return l.find(expr.ChildByFieldName("left"), path, steps-1)
	}
	if from := selection(expr); len(from) > 0 && from[0] == "lib" {
		return l.source.library(slices.Concat(from[1:], path), steps-1)
	}
	target, ok := l.names.Resolve(l.names.Origin(expr), path)
	if !ok {
		return "", syntax.Range{}, false
	}
	if target.Import.Kind == scopes.OriginImport {
		name, ok := l.source.resolve(l.file, target.Import.Expr)
		if !ok {
			return "", syntax.Range{}, false
		}
		return l.source.member(name, target.Import.Rest, steps-1)
	}
	return l.definition(target.Range, path[len(path)-1], steps-1)
}

// definition follows the name at r to its definition when an inherit put it there.
// Where the trail ends, the inherit is the answer.
func (l libFile) definition(r syntax.Range, name string, steps int) (string, syntax.Range, bool) {
	var inherit syntax.Node
	l.tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "inherit", "inherit_from":
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				if attr.Range() == r {
					inherit = n
				}
			}
		}
		return inherit.IsZero()
	})
	switch inherit.Kind() {
	case "inherit":
		ref := l.names.ReferenceAt(r.Start)
		if steps > 0 && ref != nil && ref.Target != nil && ref.Target.Kind != scopes.Builtin {
			return l.definition(ref.Target.NameRange, name, steps-1)
		}
	case "inherit_from":
		if file, r, ok := l.find(inherit.ChildByFieldName("expression"), []string{name}, steps); ok {
			return file, r, true
		}
	}
	return l.file, r, true
}
