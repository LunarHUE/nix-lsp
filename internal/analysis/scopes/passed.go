package scopes

import (
	"iter"
	"path"
	"path/filepath"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passed.go lets another package say what the parameters of a file stand for. Only
// the callers know, and they are in other files.

// Parameter is an argument of the function that a file is, or an attribute of one.
type Parameter struct {
	// Args counts the arguments that the function takes before this one.
	Args int
	// Path is selected from the argument. For a formal it starts with its name.
	Path []string
}

// Passed returns where the value of a parameter comes from, or an unknown origin. The
// answer must make sense in every file, so it has no expression.
type Passed func(Parameter) Origin

// WithPassed returns f with an answer for its parameters. f itself stays as it is,
// because it is kept for as long as the text of the file is the same.
func (f *File) WithPassed(passed Passed) *File {
	if f == nil {
		return nil
	}
	with := *f
	with.passed = passed
	return &with
}

// originParameter is a parameter that Passed has not been asked about, with the
// attributes selected from it in Rest and the arguments before it in Args. It never
// leaves the walker.
const originParameter OriginKind = -1

// parameter returns the origin of a name that is an argument of the whole file.
func (w *originWalker) parameter(b *Binding) Origin {
	if w.file.passed == nil {
		return Origin{}
	}
	args, ok := w.file.ArgumentsBefore(b.DefScope)
	if !ok {
		return Origin{}
	}
	o := Origin{Kind: originParameter, Args: args}
	if b.Kind == FormalParam {
		o.Rest = []string{b.Name}
	}
	return o
}

// ArgumentsBefore counts the arguments that the file takes before those of the function
// with scope s. It is not ok for a function that is not the value of the file.
func (f *File) ArgumentsBefore(s *Scope) (args int, ok bool) {
	n := syntax.Unwrap(f.body)
	for ; n.Kind() == "function_expression"; args++ {
		if s != nil && s.Kind == ScopeFunction && n.Range() == s.Range {
			return args, true
		}
		n = syntax.Unwrap(n.ChildByFieldName("body"))
	}
	return 0, false
}

// settled asks where a parameter comes from. Any other origin stays as it is.
func (w *originWalker) settled(o Origin) Origin {
	if o.Kind != originParameter {
		return o
	}
	if o = w.file.passed(Parameter{Args: o.Args, Path: o.Rest}); o.Kind == OriginPath && !w.paths {
		return Origin{}
	}
	return o
}

// selectParameter selects path from the parameter o. It asks for the whole path, since
// the callers can agree about an attribute of two sets that differ.
func (w *originWalker) selectParameter(expr syntax.Node, o Origin, path []string) Origin {
	o.Rest = append(slices.Clip(o.Rest), path...)
	if known := w.settled(o); known.Kind != OriginUnknown {
		return known
	}
	if known := w.flakeLib(expr, path); known.Kind != OriginUnknown {
		return known
	}
	return o
}

// originMerge is `left // right`. Only ArgumentOrigin reads it.
const originMerge OriginKind = -2

func (w *originWalker) merge(expr syntax.Node) Origin {
	return Origin{Kind: originMerge, merged: []Origin{
		w.origin(expr.ChildByFieldName("left")), w.origin(expr.ChildByFieldName("right"))}}
}

// selectMerged selects name from a merge. certain is false when a set that wins may have
// the name.
func (w *originWalker) selectMerged(o Origin, name string) (value Origin, has, certain bool) {
	switch o.Kind {
	case originMerge:
	case originParameter: // whether it has the name is for its callers to say
		return w.selectName(o, name), false, false
	default:
		_, value, has = w.step(o.set, name)
		return value, has, has || o.complete()
	}
	if value, has, certain = w.selectMerged(o.merged[1], name); has || !certain {
		return value, has, certain
	}
	return w.selectMerged(o.merged[0], name)
}

// ArgumentOrigin returns where the value at path in an argument of a call comes from.
// inside reports that the value is a set or function of this file, or an argument that
// it got itself, so that a longer path may lead further.
func (f *File) ArgumentOrigin(argument syntax.Node, path []string) (o Origin, inside bool) {
	w := newWalker(f)
	w.merges, w.paths = true, true
	o = w.origin(argument)
	for _, name := range path {
		o = w.selectName(o, name)
	}
	inside = o.Kind == OriginValue || o.Kind == originMerge || o.Kind == originParameter
	o = w.finish(o)
	return o, inside && o.Kind == OriginUnknown || o.Kind == OriginValue
}

// ArgumentNames returns the names that the set at path in an argument of a call has. It
// is not ok when there can be others.
func (f *File) ArgumentNames(argument syntax.Node, path ...string) (names []string, ok bool) {
	w := newWalker(f)
	o := w.finish(w.selectFrom(argument, w.origin(argument), path))
	return o.Names(), o.complete()
}

// ParameterOf returns the parameter of the file that expr is.
func (f *File) ParameterOf(expr syntax.Node) (p Parameter, ok bool) {
	file := f.WithPassed(func(asked Parameter) Origin {
		p, ok = asked, true
		return Origin{}
	})
	file.Origin(expr)
	return p, ok
}

// ParameterAt returns the parameter that path selected from base is. It is stricter than
// ParameterOf: a value that is made from a parameter does not count.
func (f *File) ParameterAt(base syntax.Node, path ...string) (Parameter, bool) {
	if f == nil || base.IsZero() {
		return Parameter{}, false
	}
	w := newWalker(f.WithPassed(nobodyPasses))
	o := w.selectFrom(base, w.origin(base), path)
	return Parameter{Args: o.Args, Path: o.Rest}, o.Kind == originParameter && w.fuel > 0
}

func nobodyPasses(Parameter) Origin { return Origin{} }

// ParameterNamed returns the parameter that b, a name in the head of a function, is.
func (f *File) ParameterNamed(b *Binding) (Parameter, bool) {
	if b.Kind != Param && b.Kind != FormalParam && b.Kind != AtPattern {
		return Parameter{}, false
	}
	args, ok := f.ArgumentsBefore(b.DefScope)
	p := Parameter{Args: args}
	if b.Kind == FormalParam {
		p.Path = []string{b.Name}
	}
	return p, ok
}

// ParameterUses returns the places that name an attribute of a parameter, or a formal,
// called name, with the parameter that each of them is.
func (f *File) ParameterUses(tree *syntax.Tree, name string) iter.Seq2[Parameter, []syntax.Range] {
	return func(yield func(Parameter, []syntax.Range) bool) {
		for _, b := range f.Bindings {
			if b.Name != name || b.Kind != FormalParam {
				continue
			}
			p, ok := f.ParameterNamed(b)
			if !ok {
				continue
			}
			at := []syntax.Range{b.NameRange}
			for _, r := range b.Var.Refs {
				at = append(at, r.Range)
			}
			if !yield(p, at) {
				return
			}
		}
		more := true
		selected := func(base syntax.Node, path []string, at syntax.Range) {
			if !more || path[len(path)-1] != name {
				return
			}
			if p, ok := f.ParameterAt(base, path...); ok {
				more = yield(p, []syntax.Range{at})
			}
		}
		tree.Walk(func(n syntax.Node) bool {
			switch n.Kind() {
			case "select_expression":
				var path []string
				for _, segment := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
					name, ok := segment.Static()
					if !ok {
						break
					}
					path = append(path, name)
					selected(n.ChildByFieldName("expression"), path, segment.Range())
				}
			case "inherit_from":
				for _, attr := range syntax.AttrPathOf(n.ChildByFieldName("attrs")) {
					if name, ok := attr.Static(); ok {
						selected(n.ChildByFieldName("expression"), []string{name}, attr.Range())
					}
				}
			}
			return more
		})
	}
}

// ArgumentPlace is where an argument of a call gets the attribute at a path.
type ArgumentPlace struct {
	// Range is the name that the call gives the value to, if Here is set.
	Range syntax.Range
	Here  bool
	// Names are those of the value, if it is a set of this file.
	Names []string
	// Import or Passed have the value if it is not in this file. If Here is not set they
	// have its place too. Passed is a parameter of this file.
	Import Origin
	Passed *Parameter
}

// ResolveArgument returns where an argument of a call gets the attribute at path. For no
// path that is the name of the argument, or else the argument itself.
func (f *File) ResolveArgument(argument syntax.Node, path []string) (at ArgumentPlace, ok bool) {
	w := newWalker(f.WithPassed(nobodyPasses))
	w.merges = true
	argument = syntax.Unwrap(argument)
	o := w.origin(argument)
	if len(path) == 0 && o.Kind != originParameter {
		at.Range, at.Here = argument.Range(), true
		if argument.Kind() == "variable_expression" {
			if r := f.ReferenceAt(at.Range.Start); r != nil && r.Target != nil && r.Target.Kind != Builtin {
				at.Range = r.Target.NameRange
			}
		}
	}
	for i, name := range path {
		if o, ok = w.holder(o, name); !ok {
			return ArgumentPlace{}, false
		}
		if o.Kind != OriginValue {
			o.Rest, at.Here = slices.Concat(o.Rest, path[i:]), false
			break
		}
		at.Range, o, at.Here = w.step(o.set, name)
		if !at.Here {
			return ArgumentPlace{}, false
		}
	}
	switch o.Kind {
	case originParameter:
		at.Passed = &Parameter{Args: o.Args, Path: o.Rest}
	case OriginImport:
		at.Import = o
	default:
		at.Names = o.mergedNames()
	}
	return at, w.fuel > 0
}

// holder returns the part of a merge that name comes from: a set of this file that has
// it, or a parameter or import that no set after it overrides.
func (w *originWalker) holder(o Origin, name string) (Origin, bool) {
	switch o.Kind {
	case originMerge:
		left, right := o.merged[0], o.merged[1]
		if in, ok := w.holder(right, name); ok {
			return in, in.Kind == OriginValue // whether another one has it, this file cannot tell
		}
		if !right.lacks() {
			return Origin{}, false
		}
		return w.holder(left, name)
	case OriginValue:
		_, _, has := w.step(o.set, name)
		return o, has
	}
	return o, o.Kind == originParameter || o.Kind == OriginImport
}

// lacks reports whether all names of o are known, so that one that holder did not find is
// not in it.
func (o Origin) lacks() bool {
	if o.Kind == originMerge {
		return o.merged[0].lacks() && o.merged[1].lacks()
	}
	return o.complete()
}

func (o Origin) mergedNames() []string {
	if o.Kind != originMerge {
		return o.Names()
	}
	names := o.merged[0].mergedNames()
	for _, name := range o.merged[1].mergedNames() {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// NamedUses returns the binding that gives a name to value, with the expressions that use
// the name. b is nil if value has none of its own.
func (f *File) NamedUses(tree *syntax.Tree, value syntax.Node) (b *Binding, uses []syntax.Node) {
	parent := value.Parent()
	if parent.Kind() != "binding" {
		return nil, nil
	}
	if b = f.BindingAt(parent.ChildByFieldName("attrpath").Range().Start); b == nil || b.Var == nil {
		return nil, nil
	}
	for _, r := range b.Var.Refs {
		uses = append(uses, tree.ExpressionSpanning(tree.OffsetAt(r.Range.Start), tree.OffsetAt(r.Range.End)))
	}
	return b, uses
}

// Abroad returns o without what only makes sense in the file it is from, which is in
// folder.
func (o Origin) Abroad(folder string) Origin {
	if o.Kind == OriginPath || o.Kind == OriginData {
		o.Path = AbsolutePath(folder, o.Path)
	}
	return Origin{Kind: o.Kind, Rest: o.Rest, Path: o.Path, TOML: o.TOML, Input: o.Input}
}

// AbsolutePath returns p, a path that a file in folder names, as an absolute one with
// slashes.
func AbsolutePath(folder, p string) string {
	if path.IsAbs(p) || filepath.IsAbs(filepath.FromSlash(p)) {
		return p
	}
	return path.Join(filepath.ToSlash(folder), p)
}

// Same reports whether two origins from Abroad are the same place.
func (o Origin) Same(other Origin) bool {
	return o.Kind == other.Kind && o.Path == other.Path && o.TOML == other.TOML && o.Input == other.Input && slices.Equal(o.Rest, other.Rest)
}

// Select returns the origin of the attributes at path of an origin from Abroad.
func (o Origin) Select(path ...string) Origin {
	if o.Kind == OriginPath && len(path) > 0 {
		return Origin{}
	}
	o.Rest = slices.Concat(o.Rest, path)
	return o
}
