package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// lib.go finds uses of nixpkgs' function library and package set. Like Origin, it
// answers only when the file leaves no other reading.

// LibPath returns the path below nixpkgs' `lib` of the value of expr with the
// attributes in more selected from it. It does not check that lib has the path.
func (f *File) LibPath(expr syntax.Node, more ...string) ([]string, bool) {
	w := newWalker(f)
	o := w.origin(expr)
	if o.Kind == OriginUnknown {
		if env, name, ok := w.innermostWith(expr); ok {
			expr, o = syntax.Node{}, w.selectName(env, name)
		}
	}
	return w.finish(w.selectFrom(expr, o, more)).libPath()
}

func (o Origin) libPath() ([]string, bool) {
	switch {
	case o.Kind == OriginLib:
		return o.Rest, true
	case o.Kind == OriginPackages && len(o.Rest) > 0 && o.Rest[0] == "lib":
		return o.Rest[1:], true
	}
	return nil, false
}

// PackagePath returns the path below the package set of the value of expr. A
// formal without a default counts, because callPackage fills it from there.
func (f *File) PackagePath(expr syntax.Node) ([]string, bool) {
	w := newWalker(f)
	if o := w.finish(w.origin(expr)); o.Kind != OriginUnknown {
		return o.Rest, o.Kind == OriginPackages
	}
	var path []string
	if expr = syntax.Unwrap(expr); expr.Kind() == "select_expression" && expr.ChildByFieldName("default").IsZero() {
		var ok bool
		if path, ok = syntax.StaticPath(expr.ChildByFieldName("attrpath")); !ok {
			return nil, false
		}
		expr = syntax.Unwrap(expr.ChildByFieldName("expression"))
	}
	if expr.Kind() != "variable_expression" {
		return nil, false
	}
	r := f.lastReference(expr.Range().Start)
	if r == nil {
		return nil, false
	}
	if env, name, ok := w.innermostWith(expr); ok {
		path = append(append(append([]string{}, env.Rest...), name), path...)
		return path, env.Kind == OriginPackages && w.fuel > 0
	}
	formal := r.Target != nil && r.Target.Kind == FormalParam && r.Target.Value.IsZero()
	return append([]string{r.Name}, path...), formal
}

// TopOrigin returns where the file's own value comes from, after applying it to
// args arguments and selecting path.
func (f *File) TopOrigin(path []string, args int) Origin {
	w := newWalker(f)
	o := w.applied(f.body, args)
	for _, name := range path {
		o = w.selectName(o, name)
	}
	return w.finish(o)
}

// innermostWith returns the set that Nix asks first for the name expr, which must
// be one that no binding defines.
func (w *originWalker) innermostWith(expr syntax.Node) (env Origin, name string, ok bool) {
	expr = syntax.Unwrap(expr)
	r := w.file.lastReference(expr.Range().Start)
	if expr.Kind() != "variable_expression" || r == nil || r.Target != nil {
		return Origin{}, "", false
	}
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind == ScopeWith {
			return w.settled(w.origin(s.Env)), r.Name, true
		}
	}
	return Origin{}, "", false
}

// flakeLib reads `nixpkgs.lib` in a path from an unknown value, which is how a
// flake reaches the lib of its input.
func (w *originWalker) flakeLib(base syntax.Node, path []string) Origin {
	for i, name := range path {
		if name != "lib" {
			continue
		}
		if i > 0 && path[i-1] == "nixpkgs" || i == 0 && w.isNixpkgs(syntax.Unwrap(base)) {
			return Origin{Kind: OriginLib, Rest: path[i+1:]}
		}
		break
	}
	return Origin{}
}

// libOfWith returns the origin of a lib that no binding defines. Only the package
// set is known to bring one into scope.
func (w *originWalker) libOfWith(r *Reference) Origin {
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind == ScopeWith {
			if env := w.settled(w.origin(s.Env)); env.Kind == OriginPackages && len(env.Rest) == 0 {
				return Origin{Kind: OriginLib}
			}
			break
		}
	}
	return Origin{}
}

// libFormal returns the origin of a parameter called lib. A default says what the
// author expects, so it must be nixpkgs' lib too.
func (w *originWalker) libFormal(b *Binding) Origin {
	if !b.Value.IsZero() {
		if path, ok := w.origin(b.Value).libPath(); !ok || len(path) > 0 {
			return Origin{}
		}
	}
	return Origin{Kind: OriginLib}
}

// LibraryName is a name in nixpkgs' lib or package set.
type LibraryName struct {
	Lib bool
	// Path is where the name is below lib or the package set.
	Path  []string
	Range syntax.Range
}

// LibraryNameAt returns the library name at pos. A package's name counts only at
// the end of its path or on the way there, like one in lib.
func (f *File) LibraryNameAt(tree *syntax.Tree, pos syntax.Position) (LibraryName, bool) {
	name, ok := NameAt(tree, pos)
	if !ok {
		return LibraryName{}, false
	}
	if path, ok := f.LibPath(name.Base, name.Path...); ok && len(path) > 0 {
		return LibraryName{Lib: true, Path: path, Range: name.Range}, true
	}
	path, ok := f.PackagePath(name.Base)
	path = append(slices.Clip(path), name.Path...)
	return LibraryName{Path: path, Range: name.Range}, ok && len(path) > 0
}
