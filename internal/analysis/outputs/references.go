package outputs

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Which names stand for the workspace's own flake:
//
//  1. In flake.nix, `self` in the head of the outputs function, and `<name>.self`
//     for the name of its whole argument, as in `inputs@{ ... }:` or `inputs:`.
//  2. In any function, `self` or `outputs` as a destructured argument, as in
//     `{ self, ... }:`, unless it has a default other than null. The conventional
//     `outputs` is `self.outputs`. Neither counts next to `super`, `prev`,
//     `final` or `root`: those sets belong to overlays and to haumea. Neither
//     counts in a library's helper, `{ self, ... }: config: channels:`, because
//     the flakes that call the library pass their own self.
//  3. In any function, `inputs.self` for an argument `inputs` of either form.
//  4. `self:` as the whole file, if what follows is a module's `{ ... }:`.
//     Otherwise a plain `self:` is an overlay (`self: super:`) or a fixpoint
//     (`lib.fix (self: ...)`), and never counts.
//  5. A name that `inherit (inputs) self;` or `inherit (self) outputs;` takes from
//     one of the above. Any other local definition hides the flake, and so does
//     `let self = ...`.
//
// `self.outputs.x` is `self.x`. Attributes that Nix itself adds to a flake, such as
// `self.rev`, are not outputs.

// Reference is a use of one of the flake's own outputs.
type Reference struct {
	// Path is the output, followed by any attributes selected from its value. It
	// ends before the first computed name, except that a computed system is
	// AnySystem.
	Path []string
	// Ranges spells each name of Path.
	Ranges []syntax.Range
	// Base is the name before Path that stands for the flake: `self` or `outputs`.
	// In an inherit it belongs to the source, away from the inherited name.
	Base syntax.Range
}

// Names returns where r spells the output at path, if r is that output or
// something inside it.
func (r Reference) Names(path []string) (syntax.Range, bool) {
	if len(path) == 0 || len(path) > len(r.Path) || !slices.EqualFunc(path, r.Path[:len(path)], sameName) {
		return syntax.Range{}, false
	}
	return r.Ranges[len(path)-1], true
}

// References returns every use of the flake's own outputs in source order, except
// that inherited names come before the source they are taken from.
func References(tree *syntax.Tree, file *scopes.File) []Reference {
	if tree == nil || file == nil {
		return nil
	}
	f := newFinder(tree, file)
	var refs []Reference
	tree.Walk(func(node syntax.Node) bool {
		refs = append(refs, f.visit(node)...)
		return true
	})
	return refs
}

// ReferenceAt returns the use at pos and the index in Path of the name there. The
// index is -1 on the Base. The end of a name counts as on it.
func ReferenceAt(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (r Reference, segment int, ok bool) {
	if tree == nil || file == nil {
		return Reference{}, 0, false
	}
	f := newFinder(tree, file)
	offset := tree.OffsetAt(pos)
	tree.Walk(func(node syntax.Node) bool {
		if offset < node.StartByte() || node.EndByte() < offset {
			return false
		}
		if node.Kind() == "interpolation" && node.StartByte() < offset && offset < node.EndByte() {
			ok = false // a name in here is not the name around it
		}
		for _, ref := range f.visit(node) {
			if i := slices.IndexFunc(ref.Ranges, func(at syntax.Range) bool { return touches(at, pos) }); i >= 0 {
				r, segment, ok = ref, i, true
			} else if touches(ref.Base, pos) && !ok {
				r, segment, ok = ref, -1, true
			}
		}
		return true
	})
	if !ok {
		return Reference{}, 0, false
	}
	return r, segment, true
}

func touches(r syntax.Range, pos syntax.Position) bool {
	return !before(pos, r.Start) && !before(r.End, pos)
}

func before(a, b syntax.Position) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character
}

// function is what the rules need to know about a function around a name.
type function struct {
	wholeFile bool // the value of the file itself
	outputs   bool // the outputs of flake.nix
	foreign   bool // its `self` is an overlay's or haumea's
	node      syntax.Node
}

type finder struct {
	file    *scopes.File
	outputs syntax.Node // the outputs function of a flake.nix, or zero
	body    syntax.Node // the value of the file
	// functions holds the functions visited so far. Every function around a node
	// is visited before it.
	functions map[syntax.Range]function
}

func newFinder(tree *syntax.Tree, file *scopes.File) *finder {
	return &finder{
		file:      file,
		outputs:   syntax.Unwrap(outputsExpr(tree.Body())),
		body:      syntax.Unwrap(tree.Body()),
		functions: make(map[syntax.Range]function),
	}
}

// visit returns the references that node makes.
func (f *finder) visit(node syntax.Node) []Reference {
	switch node.Kind() {
	case "function_expression":
		fn := function{node: node, wholeFile: node == f.body, outputs: node == f.outputs}
		for _, formal := range node.ChildByFieldName("formals").NamedChildren() {
			switch formal.ChildByFieldName("name").Text() {
			case "super", "prev", "final", "root":
				fn.foreign = !fn.outputs
			}
		}
		f.functions[node.Range()] = fn
	case "select_expression":
		if r, _, ok := f.chain(node); ok && len(r.Path) > 0 {
			return []Reference{r}
		}
	case "inherit_from":
		return f.inherited(node)
	}
	return nil
}

// inherited returns a reference for each name in `inherit (self.a) b c;`. The
// source is a reference of its own when it selects something.
func (f *finder) inherited(node syntax.Node) []Reference {
	source, open, ok := f.chain(node.ChildByFieldName("expression"))
	if !ok || !open {
		return nil
	}
	var refs []Reference
	for _, attr := range syntax.AttrPathOf(node.ChildByFieldName("attrs")) {
		r := source
		r.Path, r.Ranges = slices.Clip(r.Path), slices.Clip(r.Ranges)
		if r.add(syntax.AttrPath{attr}) && len(r.Path) > len(source.Path) {
			refs = append(refs, r)
		}
	}
	return refs
}

// chain reads `self`, `self.a.b` or `inputs.self.a.b`. open is false when the path
// ends early, at a computed name.
func (f *finder) chain(node syntax.Node) (r Reference, open, ok bool) {
	node = parens(node)
	var path syntax.AttrPath
	if node.Kind() == "select_expression" {
		path = syntax.AttrPathOf(node.ChildByFieldName("attrpath"))
		node = parens(node.ChildByFieldName("expression"))
	}
	if node.Kind() != "variable_expression" {
		return Reference{}, false, false
	}
	switch f.meaning(node.Range().Start, 0) {
	case ownFlake:
		r.Base = node.Range()
	case ownInputs:
		if name, ok := first(path); !ok || name != "self" {
			return Reference{}, false, false
		}
		r.Base, path = path[0].Range(), path[1:]
	default:
		return Reference{}, false, false
	}
	return r, r.add(path), true
}

// add appends names to the path. It reports false once a name is computed.
func (r *Reference) add(names syntax.AttrPath) bool {
	for _, segment := range names {
		name, ok := segment.Static()
		switch {
		case ok && len(r.Path) == 0 && name == "outputs":
			r.Base = segment.Range()
			continue
		case ok && len(r.Path) == 0 && slices.Contains(metadata, name):
			return false
		case !ok && len(r.Path) == 1 && isPerSystem(r.Path[0]):
			name = AnySystem
		case !ok:
			return false
		}
		r.Path, r.Ranges = append(r.Path, name), append(r.Ranges, segment.Range())
	}
	return true
}

// metadata lists what Nix adds to a flake beside its outputs.
var metadata = []string{
	"_type", "dirtyRev", "dirtyShortRev", "inputs", "lastModified", "lastModifiedDate",
	"narHash", "outPath", "rev", "revCount", "shortRev", "sourceInfo", "submodules",
}

func first(path syntax.AttrPath) (string, bool) {
	if len(path) == 0 {
		return "", false
	}
	return path[0].Static()
}

func parens(node syntax.Node) syntax.Node {
	for node.Kind() == "parenthesized_expression" {
		node = node.ChildByFieldName("expression")
	}
	return node
}

type meaning int

const (
	somethingElse meaning = iota
	ownFlake              // the flake, or its outputs
	ownInputs             // a set whose `self` is the flake
)

// maxInherits bounds a chain of names that are each inherited from the next.
const maxInherits = 4

// meaning says what the name used at pos stands for, by the rules above.
func (f *finder) meaning(pos syntax.Position, inherits int) meaning {
	r := f.file.ReferenceAt(pos)
	if r == nil || r.Range.Start != pos || r.Target == nil || inherits > maxInherits {
		return somethingElse
	}
	b := r.Target
	switch b.Kind {
	case scopes.InheritEntry:
		return f.meaningOfInherited(b, inherits)
	case scopes.Param, scopes.AtPattern, scopes.FormalParam:
	default:
		return somethingElse
	}
	fn, ok := f.functions[b.DefScope.Range]
	switch {
	case !ok:
		return somethingElse
	case b.Kind == scopes.FormalParam:
		return fn.formal(b)
	case fn.outputs || b.Kind == scopes.Param && b.Name == "inputs":
		return ownInputs
	case b.Kind == scopes.Param && b.Name == "self" && fn.wholeFile:
		body := syntax.Unwrap(fn.node.ChildByFieldName("body"))
		if !body.ChildByFieldName("formals").IsZero() {
			return ownFlake
		}
	}
	return somethingElse
}

// formal applies the rules to a name in `{ self, ... }:`.
func (fn function) formal(b *scopes.Binding) meaning {
	if !b.Value.IsZero() && b.Value.Text() != "null" {
		return somethingElse
	}
	switch b.Name {
	case "inputs":
		return ownInputs
	case "self":
	case "outputs":
		if fn.outputs {
			return somethingElse // an input with that name
		}
	default:
		return somethingElse
	}
	if fn.foreign {
		return somethingElse
	}
	if !fn.outputs && isHelper(fn.node) {
		return somethingElse
	}
	return ownFlake
}

// isHelper reports whether what follows `{ ... }:` is a plain argument that a
// library's caller gives. An overlay, a system and a package set are not that.
func isHelper(fn syntax.Node) bool {
	body := syntax.Unwrap(fn.ChildByFieldName("body"))
	if body.Kind() != "function_expression" || !body.ChildByFieldName("formals").IsZero() {
		return false
	}
	switch body.ChildByFieldName("universal").Text() {
	case "final", "_final", "system", "pkgs":
		return false
	}
	return true
}

func (f *finder) meaningOfInherited(b *scopes.Binding, inherits int) meaning {
	if len(b.Var.Defs) > 1 {
		return somethingElse
	}
	if b.Entry().Kind() == "inherit" {
		return f.meaning(b.NameRange.Start, inherits+1)
	}
	source := parens(b.Entry().ChildByFieldName("expression"))
	if source.Kind() != "variable_expression" {
		return somethingElse
	}
	switch from := f.meaning(source.Range().Start, inherits+1); {
	case from == ownInputs && b.Name == "self", from == ownFlake && b.Name == "outputs":
		return ownFlake
	case from == ownFlake && b.Name == "inputs":
		return ownInputs
	}
	return somethingElse
}
