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
	file *scopes.File
	root value
}

// File is another file that a value comes from: a path literal, or an import of
// one applied to Args arguments.
type File struct {
	imports.Ref
	Args int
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
}

// Of returns the outputs of the flake.nix in tree.
func Of(tree *syntax.Tree, file *scopes.File) *Outputs {
	expr := outputsExpr(tree)
	if expr.IsZero() {
		return &Outputs{file: file}
	}
	return &Outputs{file: file, root: call(lazy(expr, nil), unknownArg)}
}

// OfImport returns the value of a file after applying it to args arguments.
func OfImport(tree *syntax.Tree, file *scopes.File, args int) *Outputs {
	root := value{}
	if tree != nil {
		root = lazy(tree.Body(), nil)
	}
	for range args {
		root = call(root, unknownArg)
	}
	return &Outputs{file: file, root: root}
}

// OfModule returns the outputs that a flake-parts module file defines. args is
// the number of arguments before the module itself.
func OfModule(tree *syntax.Tree, file *scopes.File, args int) *Outputs {
	o := OfImport(tree, file, args)
	o.root = value{kind: moduleValue, args: []value{o.root}}
	return o
}

// Find returns where path is defined. Several places can define one path when it
// holds AnySystem, or when flake-parts merges them.
func (o *Outputs) Find(path []string) []Definition {
	if o == nil || o.file == nil || len(path) == 0 {
		return nil
	}
	w := newWalker(o.file)
	at := w.follow(o.root, path)
	var defs []Definition
	for _, h := range at {
		d := Definition{Range: h.at, Value: w.written(h.value)}
		v := w.force(h.value)
		// `inherit (import ./x) a;` defines a here, whatever ./x holds.
		inside := len(v.rest) > 0 && h.spelled
		if (v.kind == fileValue || v.kind == pathValue) && !inside {
			d.File, d.Rest = &v.file, v.rest
			if !h.named {
				d.Range = v.file.Range
			}
		}
		if (h.named || d.File != nil) && !slices.ContainsFunc(defs, d.same) {
			defs = append(defs, d)
		}
	}
	if w.fuel <= 0 {
		return nil
	}
	return defs
}

// follow returns what path leads to from v.
func (w *walker) follow(v value, path []string) []hit {
	at := []hit{{value: v}}
	for _, name := range path {
		var next []hit
		for _, from := range at {
			hits, _ := w.step(from.value, name)
			for _, h := range hits {
				if h.spelled = h.named; !h.named {
					h.named, h.at = from.named, from.at
				}
				next = append(next, h)
			}
		}
		at = next
	}
	return at
}

func (d Definition) same(other Definition) bool {
	return d.Range == other.Range && slices.Equal(d.Rest, other.Rest) &&
		(d.File == nil) == (other.File == nil) && (d.File == nil || *d.File == *other.File)
}

// Modules returns the files that flake-parts reads more outputs from. Ask
// OfModule(file, Args) of each the same question. It is empty for other flakes.
func (o *Outputs) Modules() []File {
	if o == nil || o.file == nil {
		return nil
	}
	w := newWalker(o.file)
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

// outputsExpr returns the value of `outputs` in a flake.nix, which Nix requires
// to be a literal attribute set, or zero for any other file.
func outputsExpr(tree *syntax.Tree) syntax.Node {
	if tree == nil || tree.Body().Kind() != "attrset_expression" {
		return syntax.Node{}
	}
	for _, entry := range tree.Body().Entries() {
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
