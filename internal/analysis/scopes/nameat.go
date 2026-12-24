package scopes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// nameat.go finds the name at a position and what it is selected from. Every feature
// that asks where a name comes from starts here and goes on with Origin.

// Name is a name that is read: `c` in `a.b.c`, in `inherit (a.b) c;` or on its own.
type Name struct {
	// Base is what Path is selected from. A name on its own is its own Base and has
	// no Path.
	Base  syntax.Node
	Path  []string
	Range syntax.Range
	// Input is the Origin.Input of the package set that PackageNameAt found the name in.
	Input string
}

// NameAt returns the name read at pos. A computed name, or one after a computed name,
// is not known.
func NameAt(tree *syntax.Tree, pos syntax.Position) (Name, bool) {
	node := deepestTouching(tree, pos)
	if node.Kind() == "string_fragment" {
		node = node.Parent() // a quoted name
	}
	if node.IsZero() {
		return Name{}, false
	}
	found := Name{Range: node.Range()}
	parent := node.Parent()
	switch around := parent.Parent(); {
	case parent.Kind() == "variable_expression":
		found.Base = parent
	case parent.Kind() == "inherited_attrs" && around.Kind() == "inherit_from":
		return inheritedName(around, node)
	case parent.Kind() == "inherited_attrs":
		found.Base = node
	case parent.Kind() == "attrpath" && around.Kind() == "select_expression":
		found.Base = around.ChildByFieldName("expression")
		for _, segment := range parent.NamedChildren() {
			name, ok := syntax.StaticName(segment)
			if !ok {
				return Name{}, false
			}
			found.Path = append(found.Path, name)
			if segment.StartByte() == node.StartByte() {
				break
			}
		}
	default:
		return Name{}, false
	}
	return found, true
}

func inheritedName(from, attr syntax.Node) (Name, bool) {
	name, ok := syntax.StaticName(attr)
	return Name{Base: from.ChildByFieldName("expression"), Path: []string{name}, Range: attr.Range()}, ok
}

// InheritSource returns `set` for a name from `inherit (set) name;`.
func (b *Binding) InheritSource() syntax.Node {
	if b.entry.Kind() != "inherit_from" {
		return syntax.Node{}
	}
	return b.entry.ChildByFieldName("expression")
}

// ResolveName returns what defines a name. A variable that a binding defines, other
// than by an `inherit (set)`, leads nowhere, because SymbolAt has its definition.
func (f *File) ResolveName(name Name) (Target, bool) {
	if len(name.Path) > 0 {
		return f.ResolveApplied(name.Base, name.Path, AllArgs)
	}
	r := f.lastReference(name.Range.Start)
	if r == nil || r.Range.Start != name.Range.Start {
		return Target{}, false
	}
	if r.Target != nil {
		source := r.Target.InheritSource()
		return f.Resolve(f.Origin(source), []string{r.Name})
	}
	w := newWalker(f)
	env, certain := w.providing(r)
	target, ok := w.answer(w.resolve(env, []string{r.Name}))
	return target, ok && certain
}

// providing returns the `with` set that provides r, which no binding defines. An
// import counts, although it may turn out not to have the name. certain is false when
// a set that Nix asks earlier is not fully known.
func (w *originWalker) providing(r *Reference) (env Origin, certain bool) {
	certain = true
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind != ScopeWith {
			continue
		}
		env := w.origin(s.Env)
		if _, _, has := w.step(env.set, r.Name); has || env.Kind == OriginImport {
			return env, certain
		}
		certain = certain && env.complete()
	}
	return Origin{}, certain
}

// PackageNameAt returns the path below the package set of the name at pos. `pkgs` is
// taken at its word unless the file shows that it is some other set.
func (f *File) PackageNameAt(tree *syntax.Tree, pos syntax.Position) (Name, bool) {
	name, ok := NameAt(tree, pos)
	if !ok {
		return Name{}, false
	}
	if len(name.Path) > 0 {
		set, input, ok := f.packageSet(name.Base)
		if !ok {
			// `ctx.pkgs.jq`, where ctx is a set.
			w := newWalker(f)
			o := w.finish(w.selectFrom(name.Base, w.origin(name.Base), name.Path))
			name.Path, name.Input = o.Rest, o.Input
			return name, o.Kind == OriginPackages && len(o.Rest) > 0
		}
		name.Input = input
		name.Path = append(slices.Clip(set), name.Path...)
		return name, ok
	}
	r := f.lastReference(name.Range.Start)
	if r == nil {
		return Name{}, false
	}
	if r.Target != nil {
		// The value of any other binding says more than the package it is.
		o := f.Origin(name.Base)
		name.Path, name.Input = o.Rest, o.Input
		return name, r.Target.Kind == InheritEntry && o.Kind == OriginPackages && len(o.Rest) > 0
	}
	name.Path = []string{r.Name}
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind == ScopeWith {
			if set, input, ok := f.packageSet(s.Env); ok && len(set) == 0 {
				name.Input = input
				return name, true
			}
		}
	}
	return Name{}, false
}

// packageSet returns the path of expr below the package set, and the Origin.Input of that.
func (f *File) packageSet(expr syntax.Node) (path []string, input string, ok bool) {
	o := f.Origin(expr)
	if o.Kind == OriginPackages {
		return o.Rest, o.Input, true
	}
	expr = syntax.Unwrap(expr)
	return nil, "", !isSet(o) && expr.Kind() == "variable_expression" && expr.Text() == "pkgs"
}

// OtherPackageNameAt returns the name at pos if it is selected from something that by
// its name is a package set, such as `pkgsGo.go` or `rc.pkgs.jq`, and the file does not
// say what that is. set is how the file spells it. It can be another nixpkgs than the
// one of the project.
func (f *File) OtherPackageNameAt(tree *syntax.Tree, pos syntax.Position) (name Name, set string, ok bool) {
	name, ok = NameAt(tree, pos)
	base := syntax.Unwrap(name.Base)
	if !ok || len(name.Path) == 0 || base.Kind() != "variable_expression" {
		return Name{}, "", false
	}
	if o := f.Origin(base); isSet(o) || o.Kind != OriginUnknown && o.Kind != OriginImport {
		return Name{}, "", false
	}
	names := append([]string{base.Text()}, name.Path...)
	for i := len(names) - 2; i >= 0; i-- {
		if namesPackageSet(names[i]) {
			name.Path = names[i+1:]
			return name, strings.Join(names[:i+1], "."), true
		}
	}
	return Name{}, "", false
}

// namesPackageSet accepts pkgs, pkgsGo, clusterPkgs and clusterPkgs2505.
func namesPackageSet(name string) bool {
	if rest, ok := strings.CutPrefix(name, "pkgs"); ok {
		return rest == "" || rest[0] < 'a' || rest[0] > 'z'
	}
	return strings.HasSuffix(strings.TrimRight(name, "0123456789"), "Pkgs")
}
