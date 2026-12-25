package facts

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// File is one immutable content in one dialect, and the facts that depend on
// nothing else. New content means a new File, so a fact can never be stale and dropping a File only
// costs time. Anything that also depends on the path, the disk, git or a dataset
// does not belong here.
type File struct {
	content []byte
	dialect dialect.Dialect

	tree   Cell[*syntax.Tree]
	scopes Cell[*scopes.File]
	flake  Cell[*flake.File]
	refs   Cell[[]imports.Ref]
	units  Cell[*units.File]

	modules Cell[*scopes.Modules]
}

// NewFile returns the File for content in the dialect that allows everything. It
// keeps content without copying it, so
// the caller must not change it.
func NewFile(content []byte) *File {
	return &File{content: content}
}

// In returns the File for the same content in d.
func (f *File) In(d dialect.Dialect) *File {
	if f.dialect == d {
		return f
	}
	return &File{content: f.content, dialect: d}
}

// Content returns the text. The caller must not change it.
func (f *File) Content() []byte { return f.content }

// Tree returns the parse tree.
func (f *File) Tree(ctx context.Context) (*syntax.Tree, error) {
	return f.tree.Get(ctx, func(ctx context.Context) (*syntax.Tree, error) {
		return syntax.ParseCtx(ctx, f.content)
	})
}

// Scopes returns the scope analysis.
func (f *File) Scopes(ctx context.Context) (*scopes.File, error) {
	return fromTree(ctx, f, &f.scopes, func(tree *syntax.Tree) (*scopes.File, error) {
		return scopes.AnalyzeIn(f.dialect, tree), nil
	})
}

// FlakeModel returns the flake input model.
func (f *File) FlakeModel(ctx context.Context) (*flake.File, error) {
	return fromTree(ctx, f, &f.flake, func(tree *syntax.Tree) (*flake.File, error) {
		return flake.AnalyzeInputs(tree), nil
	})
}

// Refs returns the import references as written. Callers share the slice and must
// not change it.
func (f *File) Refs(ctx context.Context) ([]imports.Ref, error) {
	return fromTree(ctx, f, &f.refs, func(tree *syntax.Tree) ([]imports.Ref, error) {
		return imports.Refs(tree), nil
	})
}

// Modules returns what the file sets and loads as modules.
func (f *File) Modules(ctx context.Context) (*scopes.Modules, error) {
	names, err := f.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	return fromTree(ctx, f, &f.modules, func(tree *syntax.Tree) (*scopes.Modules, error) {
		return names.ModulesOf(tree), nil
	})
}

// Units returns the systemd units that the file defines and names.
func (f *File) Units(ctx context.Context) (*units.File, error) {
	return f.units.Get(ctx, func(ctx context.Context) (*units.File, error) {
		if !units.MayHave(f.content) {
			return &units.File{}, nil
		}
		tree, err := f.Tree(ctx)
		if err != nil {
			return nil, err
		}
		names, err := f.Scopes(ctx)
		if err != nil {
			return nil, err
		}
		return units.Extract(tree, names), nil
	})
}

func fromTree[T any](ctx context.Context, f *File, cell *Cell[T], analyze func(*syntax.Tree) (T, error)) (T, error) {
	return cell.Get(ctx, func(ctx context.Context) (T, error) {
		tree, err := f.Tree(ctx)
		if err != nil {
			var zero T
			return zero, err
		}
		return analyze(tree)
	})
}
