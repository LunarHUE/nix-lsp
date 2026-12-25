package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// origin.go answers where the value of an expression comes from, as far as one
// file can tell. The rules follow evaluation: a function body counts only once the
// function is applied, and an import only when it is the value itself, not a part
// of some larger expression. Everything else is unknown, so that callers answer
// nothing instead of guessing.

// OriginKind classifies where a value comes from.
type OriginKind int

const (
	// OriginUnknown is every value the rules do not cover.
	OriginUnknown OriginKind = iota
	// OriginValue is an attribute set or function written in this file.
	OriginValue
	// OriginGlobal is a Nix global: `import`, or `builtins.map` as `map`.
	OriginGlobal
	// OriginImport is the value of another file.
	OriginImport
	// OriginPackages is the nixpkgs package set.
	OriginPackages
	// OriginConfig is the module system's merged configuration.
	OriginConfig
	// OriginLib is nixpkgs' function library, reached without a package set.
	OriginLib
	// OriginPath is a path. Only ArgumentOrigin and the answers of Passed have it.
	OriginPath
	// OriginData is what a JSON or TOML file has, as Nix reads it.
	OriginData
)

// Origin is where a value comes from. The zero value is unknown.
type Origin struct {
	Kind OriginKind
	// Name is the name of an OriginGlobal, without any `builtins.`.
	Name string
	// Expr is the path argument of an OriginImport, or the function of an
	// OriginValue that is one.
	Expr syntax.Node
	// Rest holds the attributes selected from an import, package set, config or
	// lib, or from a data file.
	Rest []string
	// Args counts the arguments the value of an OriginImport is applied to, before
	// Rest is selected.
	Args int
	// Path is where an OriginPath leads, or the file of an OriginData, with slashes. It is
	// relative to the folder of the file unless it is absolute.
	Path string
	// TOML reports that an OriginData is read as TOML, not as JSON.
	TOML bool
	// Input is the flake input that an OriginPackages is of, as a path in the lock with
	// slashes. It is "" for the nixpkgs of the project, and OtherNixpkgs if the file does
	// not say.
	Input string

	// set holds the entries of an OriginValue that is an attribute set.
	set []setEntry
	// config is where an OriginConfig names config, zero if a caller does.
	config syntax.Node
	// merged holds both sides of an originMerge.
	merged []Origin
}

// setEntry is a binding, inherit or inherit_from node seen from inside its first
// depth attributes: `a.b = 1;` at depth 1 is the entry `b = 1;` of `a`.
type setEntry struct {
	node  syntax.Node
	depth int
}

// Target is what a path of attributes leads to: the name that defines it, or an
// import to continue in, with ResolveTop(Import.Rest, Import.Args) on that file.
type Target struct {
	Range  syntax.Range
	Import Origin
}

// Origin returns where the value of expr comes from.
func (f *File) Origin(expr syntax.Node) Origin {
	w := newWalker(f)
	return w.finish(w.origin(expr))
}

// WithOrigins returns the origins of the `with` environments around r, innermost
// first, which is the order Nix looks a name up in.
func (f *File) WithOrigins(r *Reference) []Origin {
	var origins []Origin
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind == ScopeWith {
			origins = append(origins, f.Origin(s.Env))
		}
	}
	return origins
}

// Resolve follows path from o to the definition of its last attribute.
func (f *File) Resolve(o Origin, path []string) (Target, bool) {
	w := newWalker(f)
	return w.answer(w.resolve(o, path))
}

// AllArgs stands for as many arguments as a function takes. Go to definition uses it
// to look into a function that nobody has applied yet.
const AllArgs = -1

// ResolveTop follows path from the file's own value after applying it to args
// arguments.
func (f *File) ResolveTop(path []string, args int) (Target, bool) {
	return f.ResolveApplied(f.body, path, args)
}

// ResolveApplied is ResolveTop for the value of expr.
func (f *File) ResolveApplied(expr syntax.Node, path []string, args int) (Target, bool) {
	w := newWalker(f)
	return w.answer(w.resolve(w.applied(expr, args), path))
}

func (w *originWalker) applied(expr syntax.Node, args int) Origin {
	o := w.origin(expr)
	for n := 0; n < args || args == AllArgs && !o.Expr.IsZero() && o.Kind == OriginValue; n++ {
		o = w.apply(o, syntax.Node{})
	}
	return o
}

// answer drops an import that was cut short. A name in this file was reached, even if
// its own value goes in a circle.
func (w *originWalker) answer(target Target, ok bool) (Target, bool) {
	return target, ok && (w.fuel > 0 || target.Import.Kind == OriginUnknown)
}

// originFuel bounds the expressions one question may visit. `a = b; b = a;` and
// `f = x: f x;` never reach a value.
const originFuel = 200

type originWalker struct {
	file *File
	fuel int
	// merges makes the walker look into `a // b`.
	merges bool
	// paths makes it read paths.
	paths bool
	// copies makes it take the path of a copy in the store for the path of the original,
	// which is right for the content of a file but not for what is around it.
	copies bool
}

func newWalker(f *File) *originWalker {
	return &originWalker{file: f, fuel: originFuel}
}

// finish drops an answer that was cut short.
func (w *originWalker) finish(o Origin) Origin {
	if o = w.settled(o); w.fuel <= 0 || o.Kind == originMerge || o.Kind == originText {
		return Origin{}
	}
	return o
}

func (w *originWalker) origin(expr syntax.Node) Origin {
	if w.fuel--; w.fuel <= 0 {
		return Origin{}
	}
	expr = syntax.Unwrap(expr)
	if function, argument, ok := syntax.Application(expr); ok {
		f := w.origin(function)
		if f.Kind == OriginUnknown {
			f = w.readerOfWith(function)
		}
		return w.apply(f, argument)
	}
	switch expr.Kind() {
	case "variable_expression", "identifier": // an inherited name is an identifier
		return w.referenceAt(expr)
	case "select_expression":
		return w.selection(expr)
	case "function_expression":
		return Origin{Kind: OriginValue, Expr: expr}
	case "attrset_expression", "rec_attrset_expression":
		return attrsetOrigin(expr)
	case "let_attrset_expression":
		return w.selectName(attrsetOrigin(expr), "body")
	case "binary_expression":
		switch operator := expr.ChildByFieldName("operator").Text(); {
		case w.merges && operator == "//":
			return w.merge(expr)
		case w.paths && operator == "+":
			return w.sum(expr)
		}
	case "path_expression":
		if w.paths {
			return w.literal(expr)
		}
	case "string_expression":
		if w.copies {
			return w.interpolated(expr)
		}
	}
	return Origin{}
}

func attrsetOrigin(expr syntax.Node) Origin {
	o := Origin{Kind: OriginValue}
	for _, entry := range childByKind(expr, "binding_set").NamedChildren() {
		o.set = append(o.set, setEntry{node: entry})
	}
	return o
}

// referenceAt returns the origin of the name used at node, which is a variable or
// an inherited attribute.
func (w *originWalker) referenceAt(node syntax.Node) Origin {
	start := node.Range().Start
	r := w.file.lastReference(start)
	if r == nil || r.Range.Start != start {
		return Origin{}
	}
	if r.Target == nil {
		// A `with` over a set that has the name, or over another file, which may,
		// overrides the convention.
		env, certain := w.providing(r)
		usual := conventionalOrigin(r.Name)
		if r.Name == "lib" {
			usual = w.libOfWith(r)
		}
		usual = usual.namedAt(node)
		switch {
		case env.Kind == OriginUnknown:
			return usual
		case !certain || env.Kind == OriginImport && (usual.Kind != OriginUnknown || r.Name == "lib"):
			return Origin{}
		}
		return w.selectName(env, r.Name)
	}
	switch r.Target.Kind {
	case Builtin:
		return Origin{Kind: OriginGlobal, Name: r.Name}
	case Param, FormalParam:
		if r.Name == "lib" {
			return w.libFormal(r.Target)
		}
		if usual := conventionalOrigin(r.Name); usual.Kind != OriginUnknown {
			return usual.namedAt(node)
		}
		return w.parameter(r.Target)
	case AtPattern:
		return w.parameter(r.Target)
	case LetBinding, RecAttr, InheritEntry:
		scope := Origin{Kind: OriginValue}
		for _, def := range r.Target.Var.Defs {
			scope.set = append(scope.set, setEntry{node: def.entry})
		}
		return w.selectName(scope, r.Name)
	}
	return Origin{}
}

// conventionalOrigin returns what a name that comes from outside the file stands
// for by convention.
func conventionalOrigin(name string) Origin {
	switch name {
	case "pkgs":
		return Origin{Kind: OriginPackages}
	case "callPackage":
		return Origin{Kind: OriginPackages, Rest: []string{name}}
	case "config":
		return Origin{Kind: OriginConfig}
	}
	return Origin{}
}

func (o Origin) namedAt(node syntax.Node) Origin {
	if o.Kind == OriginConfig {
		o.config = node
	}
	return o
}

// selection returns the origin of `base.path`.
func (w *originWalker) selection(expr syntax.Node) Origin {
	if !expr.ChildByFieldName("default").IsZero() {
		return Origin{}
	}
	base := w.origin(expr.ChildByFieldName("expression"))
	attrpath := expr.ChildByFieldName("attrpath")
	if base.Kind == OriginUnknown || base.Kind == originParameter {
		if o := w.legacyPackages(expr.ChildByFieldName("expression"), attrpath.NamedChildren()); o.Kind != OriginUnknown {
			return o
		}
	}
	path, ok := syntax.StaticPath(attrpath)
	if !ok {
		return Origin{}
	}
	return w.selectFrom(expr.ChildByFieldName("expression"), base, path)
}

// selectFrom returns the origin of path selected from expr, whose origin is o. An
// input of a flake has none, but its lib does.
func (w *originWalker) selectFrom(expr syntax.Node, o Origin, path []string) Origin {
	switch o.Kind {
	case OriginUnknown:
		return w.flakeLib(expr, path)
	case originParameter:
		return w.selectParameter(expr, o, path)
	}
	for _, name := range path {
		o = w.selectName(o, name)
	}
	return o
}

// legacyPackages reads `legacyPackages.<system>` in a path from base, an unknown value,
// which is how a flake input spells its package set. The system is often computed.
func (w *originWalker) legacyPackages(base syntax.Node, segments []syntax.Node) Origin {
	var before []string
	for i, segment := range segments {
		if name, _ := syntax.StaticName(segment); name != "legacyPackages" || i+1 == len(segments) {
			before = append(before, name)
			continue
		}
		o := Origin{Kind: OriginPackages, Input: w.inputOf(base, before)}
		for _, segment := range segments[i+2:] {
			name, ok := syntax.StaticName(segment)
			if !ok {
				return Origin{}
			}
			o.Rest = append(o.Rest, name)
		}
		return o
	}
	return Origin{}
}

// selectName returns the origin of attribute name of o.
func (w *originWalker) selectName(o Origin, name string) Origin {
	switch o.Kind {
	case OriginValue:
		_, value, _ := w.step(o.set, name)
		return value
	case originMerge:
		value, _, _ := w.selectMerged(o, name)
		return value
	case OriginGlobal:
		if o.Name == "builtins" {
			return Origin{Kind: OriginGlobal, Name: name}
		}
	case OriginPackages:
		if name == "pkgs" && len(o.Rest) == 0 {
			return o
		}
		fallthrough
	case OriginImport, OriginConfig, OriginLib, OriginData, originParameter:
		o.Rest = append(slices.Clip(o.Rest), name)
		return o
	}
	return Origin{}
}

// step finds attribute name in a set. It returns the range that spells the first
// definition, from the start of its path, and the origin of the value, which joins
// all definitions when `a.b = 1; a.c = 2;` spreads them out.
func (w *originWalker) step(set []setEntry, name string) (at syntax.Range, value Origin, found bool) {
	add := func(r syntax.Range, o Origin) {
		switch {
		case !found:
			at, value, found = r, o, true
		case isSet(value) && isSet(o):
			value.set = append(value.set, o.set...)
		}
	}
	for _, entry := range set {
		if entry.node.Kind() == "binding" {
			segments := entry.node.ChildByFieldName("attrpath").NamedChildren()
			if entry.depth >= len(segments) {
				continue
			}
			if got, ok := syntax.StaticName(segments[entry.depth]); !ok || got != name {
				continue
			}
			r := syntax.Range{Start: segments[0].Range().Start, End: segments[entry.depth].Range().End}
			if entry.depth+1 < len(segments) {
				add(r, Origin{Kind: OriginValue, set: []setEntry{{entry.node, entry.depth + 1}}})
			} else {
				add(r, w.origin(entry.node.ChildByFieldName("expression")))
			}
			continue
		}
		for _, attr := range entry.node.ChildByFieldName("attrs").NamedChildren() {
			if got, ok := syntax.StaticName(attr); !ok || got != name {
				continue
			}
			if entry.node.Kind() == "inherit_from" {
				source := entry.node.ChildByFieldName("expression")
				add(attr.Range(), w.selectFrom(source, w.origin(source), []string{name}))
			} else {
				add(attr.Range(), w.referenceAt(attr))
			}
		}
	}
	return at, value, found
}

func isSet(o Origin) bool {
	return o.Kind == OriginValue && o.Expr.IsZero()
}

// apply returns the origin of o applied to argument.
func (w *originWalker) apply(o Origin, argument syntax.Node) Origin {
	argument = syntax.Unwrap(argument)
	switch o = w.settled(o); o.Kind {
	case OriginLib:
		return w.data(o, argument)
	case OriginGlobal:
		if data := w.data(o, argument); data.Kind != OriginUnknown {
			return data
		}
		if o.Name == "import" && argument.Kind() == "spath_expression" && argument.Text() == "<nixpkgs/lib>" {
			return Origin{Kind: OriginLib}
		}
		if o.Name == "import" {
			return Origin{Kind: OriginImport, Expr: argument}
		}
	case OriginPackages:
		// callPackage imports its first argument and applies the result once, to
		// the second.
		if n := len(o.Rest); n > 0 && o.Rest[n-1] == "callPackage" && argument.Kind() == "path_expression" {
			return Origin{Kind: OriginImport, Expr: argument}
		}
		return w.data(o, argument)
	case OriginImport:
		if len(o.Rest) > 0 {
			return Origin{}
		}
		if o.Args == 0 {
			if packages := w.imported(o.Expr); packages.Kind != OriginUnknown {
				return packages
			}
		}
		o.Args++
		return o
	case OriginValue:
		if !o.Expr.IsZero() {
			return w.origin(o.Expr.ChildByFieldName("body"))
		}
	}
	return Origin{}
}

// isNixpkgs reports whether an imported expression names nixpkgs itself.
func (w *originWalker) isNixpkgs(expr syntax.Node) bool {
	switch expr.Kind() {
	case "spath_expression":
		return expr.Text() == "<nixpkgs>"
	case "select_expression":
		path, _ := syntax.StaticPath(expr.ChildByFieldName("attrpath"))
		return len(path) > 0 && path[len(path)-1] == "nixpkgs"
	case "variable_expression":
		r := w.file.lastReference(expr.Range().Start)
		if r == nil || r.Name != "nixpkgs" {
			return false
		}
		if r.Target == nil {
			return true
		}
		// `nixpkgs = ./dir;` is some other directory.
		switch syntax.Unwrap(r.Target.Value).Kind() {
		case "path_expression", "attrset_expression", "rec_attrset_expression":
			return false
		}
		return true
	}
	return false
}

// resolve follows path from o. An import ends the walk, with the attributes still
// to select in the other file.
func (w *originWalker) resolve(o Origin, path []string) (Target, bool) {
	for i, name := range path {
		switch o.Kind {
		case OriginImport:
			o.Rest = append(slices.Clip(o.Rest), path[i:]...)
			return Target{Import: o}, true
		case OriginValue:
			at, value, ok := w.step(o.set, name)
			if !ok {
				return Target{}, false
			}
			if i+1 == len(path) {
				return Target{Range: at}, true
			}
			o = value
		default:
			return Target{}, false
		}
	}
	return Target{Import: o}, o.Kind == OriginImport
}
