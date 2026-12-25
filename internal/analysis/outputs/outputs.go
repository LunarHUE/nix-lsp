package outputs

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Outputs is a set of flake outputs, or a part of one, written in one file. It
// holds the syntax tree, so do not keep it in a memoized fact.
type Outputs struct {
	root   value
	reader *Reader // nil for one that stays in its file
}

// File is another file that a value comes from: a path literal, or an import of
// one applied to Args arguments.
type File struct {
	imports.Ref
	Args int

	path string // where it is, "" if only Literal is known
}

// Definition is where a path of names is defined.
type Definition struct {
	// Range is the name that defines the last part of the path this file knows.
	// It is the path literal when the file only imports the outputs.
	Range syntax.Range
	// Value is the expression the name is bound to, after following local names.
	// It is zero for a prefix, such as `a` in `a.b = 1`.
	Value syntax.Node
	// File is set when the value comes from another file.
	File *File
	// Rest holds the names still to find in File, with
	// OfImport(File, File.Args).Find(Rest). The definition stands only if that
	// finds something.
	Rest []string

	in *source // the file that Range is in
}

// Of returns the outputs of the flake.nix in tree.
func Of(tree *syntax.Tree, file *scopes.File) *Outputs {
	return &Outputs{root: flakeRoot(newSource("", bodyOf(tree), file))}
}

func flakeRoot(flake *source) value {
	expr := outputsExpr(flake.body)
	if expr.IsZero() || flake.file == nil {
		return value{}
	}
	return call(lazy(expr, flake.top), unknownArg)
}

// OfImport returns the value of a file after applying it to args arguments.
func OfImport(tree *syntax.Tree, file *scopes.File, args int) *Outputs {
	return &Outputs{root: importRoot(newSource("", bodyOf(tree), file), args)}
}

func importRoot(from *source, args int) value {
	if from.body.IsZero() || from.file == nil {
		return value{}
	}
	root := lazy(from.body, from.top)
	for range args {
		root = call(root, unknownArg)
	}
	return root
}

func bodyOf(tree *syntax.Tree) syntax.Node {
	if tree == nil {
		return syntax.Node{}
	}
	return tree.Body()
}

// OfModule returns the outputs that a flake-parts module file defines. args is
// the number of arguments before the module itself.
func OfModule(tree *syntax.Tree, file *scopes.File, args int) *Outputs {
	o := OfImport(tree, file, args)
	o.root = value{kind: moduleValue, args: []value{o.root}}
	return o
}

func (o *Outputs) walker() *walker {
	if o.reader != nil {
		return o.reader.walker()
	}
	return newWalker()
}

// Find returns where path is defined. Several places can define one path when it
// holds AnySystem, or when flake-parts merges them.
func (o *Outputs) Find(path []string) []Definition {
	defs, _ := o.find(path)
	return defs
}

// find is Find. If it finds nothing, known says that path does not exist.
func (o *Outputs) find(path []string) (defs []Definition, known bool) {
	if o == nil || o.root.kind == unknownValue || len(path) == 0 {
		return nil, false
	}
	w := o.walker()
	at, known := w.follow(o.root, path)
	for _, h := range at {
		d := Definition{in: h.in, Range: h.at, Value: w.written(h.value)}
		v := w.force(h.value)
		// `inherit (import ./x) a;` defines a here, whatever ./x holds.
		inside := len(v.rest) > 0 && h.spelled
		if (v.kind == fileValue || v.kind == pathValue) && !inside {
			d.File, d.Rest = &v.file, v.rest
			if !h.named {
				d.in, d.Range = o.root.source(), v.file.Range
			}
		}
		if (h.named || d.File != nil) && !slices.ContainsFunc(defs, d.same) {
			defs = append(defs, d)
		}
	}
	if w.fuel <= 0 {
		return nil, false
	}
	return defs, known
}

// source returns the file that v is written in.
func (v value) source() *source {
	for v.kind == callValue || v.kind == moduleValue {
		v = v.args[0]
	}
	if v.env == nil {
		return nil
	}
	return v.env.source
}

// follow returns what path leads to from v. known is false if there can be more.
func (w *walker) follow(v value, path []string) (at []hit, known bool) {
	at, known = []hit{{value: v}}, true
	for _, name := range path {
		var next []hit
		for _, from := range at {
			hits, all := w.step(from.value, name)
			known = known && all
			for _, h := range hits {
				if h.spelled = h.named; !h.named {
					h.in, h.named, h.at = from.in, from.named, from.at
				}
				next = append(next, h)
			}
		}
		at = next
	}
	return at, known
}

func (d Definition) same(other Definition) bool {
	return d.in == other.in && d.Range == other.Range && slices.Equal(d.Rest, other.Rest) &&
		(d.File == nil) == (other.File == nil) && (d.File == nil || *d.File == *other.File)
}

// Modules returns the files that flake-parts reads more outputs from. Ask
// OfModule(file, Args) of each the same question. It is empty for other flakes.
func (o *Outputs) Modules() []File {
	if o == nil {
		return nil
	}
	w := o.walker()
	root := w.force(o.root)
	if root.kind != moduleValue {
		return nil
	}
	_, files, _ := w.modules(root.args[0])
	if w.fuel <= 0 {
		return nil
	}
	return files
}

// outputsExpr returns the value of `outputs` in the body of a flake.nix, which Nix requires
// to be a literal attribute set, or zero for any other file.
func outputsExpr(body syntax.Node) syntax.Node {
	if body.Kind() != "attrset_expression" {
		return syntax.Node{}
	}
	for _, entry := range body.Entries() {
		binding, ok := syntax.AsBinding(entry)
		if !ok {
			continue
		}
		if path, ok := syntax.StaticPath(binding.AttrPath()); ok && len(path) == 1 && path[0] == "outputs" {
			return binding.Expression()
		}
	}
	return syntax.Node{}
}
