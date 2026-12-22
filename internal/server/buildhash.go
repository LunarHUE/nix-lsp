package server

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// evalBuilds is the buildHasher that uses the evaluation. It works only while that
// is on, and has no state of its own.
type evalBuilds struct{ h *Handler }

func (b evalBuilds) Trusted(root string) bool {
	ev := b.h.evalNow()
	if ev == nil {
		return false
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	return !ev.closed && ev.engine != nil && ev.root == root
}

func (b evalBuilds) BuildHash(ctx context.Context, path string, source []byte, field fetchers.HashField) ([]byte, error) {
	ev := b.h.evalNow()
	if ev == nil || !b.Trusted(ev.root) {
		return nil, errors.New("evaluation is off")
	}
	// Nix reads the file on disk, and only if git knows it.
	name := filepath.Base(path)
	if saved, err := vfs.ReadRegular(path); err != nil || !bytes.Equal(saved, source) {
		return nil, errors.New("Save " + name + " first")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if !ev.engine.Tracked(ctx, real) {
		return nil, errors.New("git does not track " + name + ", so Nix cannot see it. Run \"git add\" for it first")
	}
	query, err := hashQuery(ev.root, real, source, field)
	if err != nil {
		return nil, err
	}
	ev.mu.Lock()
	query.Host = ev.host
	ev.mu.Unlock()
	// The evaluation may not have noticed the last save yet.
	ev.refresh(ctx)
	digest, err := ev.engine.BuildHash(ctx, query)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case ev.ctx.Err() != nil:
		return nil, errors.New("evaluation was turned off")
	case errors.Is(err, context.Canceled):
		return nil, errors.New("the files changed meanwhile. Try again")
	}
	return digest, err
}

// hashQuery describes the package around field, which stands in source, the
// content of the file at path.
func hashQuery(root, path string, source []byte, field fetchers.HashField) (eval.HashQuery, error) {
	q := eval.HashQuery{Attr: field.Attr, File: path}
	tree, err := syntax.Parse(source)
	if err != nil {
		return q, err
	}
	start := tree.OffsetAt(field.Range.Start)
	var binding syntax.Node
	tree.Walk(func(n syntax.Node) bool {
		if start < n.StartByte() || start >= n.EndByte() {
			return false
		}
		if n.Kind() == "binding" {
			binding = n
		}
		return true
	})
	if b, ok := syntax.AsBinding(binding); ok {
		q.Written, q.Known = syntax.StaticName(b.Expression())
	}
	mark := func(name syntax.AttrName) {
		text, ok := name.Static()
		if !ok {
			return
		}
		at := name.Range().Start
		column := tree.OffsetAt(at) - tree.OffsetAt(syntax.Position{Line: at.Line}) + 1
		q.Marks = append(q.Marks, eval.Mark{Name: text, Line: at.Line + 1, Column: column})
	}
	for _, entry := range binding.Parent().Parent().Entries() {
		b, ok := syntax.AsBinding(entry)
		if !ok {
			for _, child := range entry.NamedChildren() {
				if child.Kind() == "inherited_attrs" {
					for _, name := range syntax.AttrPathOf(child) {
						mark(name)
					}
				}
			}
			continue
		}
		names := syntax.AttrPathOf(b.AttrPath())
		if len(names) != 1 {
			continue
		}
		mark(names[0])
		if name, _ := names[0].Static(); name == "pname" || name == "name" {
			if text, ok := syntax.StaticName(b.Expression()); ok {
				// A set with a fixed name is not a template for several packages.
				q.Likely, q.Single = append(q.Likely, text), true
			}
		}
	}
	base := strings.TrimSuffix(filepath.Base(path), ".nix")
	q.Likely = append(q.Likely, base, filepath.Base(filepath.Dir(path)))
	q.Likely = append(q.Likely, outputsUsing(filepath.Join(root, "flake.nix"), path, start)...)
	return q, nil
}

// outputsUsing returns the names of the flake's packages that are written around
// offset in the file at path, or that mention that file.
func outputsUsing(flake, path string, offset int) []string {
	open := func(name string) (string, *syntax.Tree, *scopes.File) {
		if filepath.Ext(name) != ".nix" {
			name = filepath.Join(name, "default.nix")
		}
		if real, err := filepath.EvalSymlinks(name); err == nil {
			name = real
		}
		source, err := vfs.ReadRegular(name)
		if err != nil {
			return name, nil, nil
		}
		tree, err := syntax.Parse(source)
		if err != nil {
			return name, nil, nil
		}
		return name, tree, scopes.Analyze(tree)
	}
	var names []string
	for _, kind := range []string{"packages", "legacyPackages", "checks"} {
		for _, set := range outputs.Locate(flake, []string{kind, eval.System()}, open) {
			for _, entry := range set.Value.Entries() {
				b, ok := syntax.AsBinding(entry)
				if !ok {
					continue
				}
				name, ok := syntax.StaticPath(b.AttrPath())
				if ok && (set.Path == path && entry.StartByte() <= offset && offset < entry.EndByte() || mentions(entry, set.Path, path)) {
					names = append(names, name[0])
				}
			}
		}
	}
	return names
}

// mentions reports whether a path literal below n, in the file at from, is path or
// its directory.
func mentions(n syntax.Node, from, path string) bool {
	found := false
	var visit func(syntax.Node)
	visit = func(n syntax.Node) {
		if n.Kind() == "path_expression" {
			target := filepath.Join(filepath.Dir(from), filepath.FromSlash(n.Text()))
			found = found || target == path || filepath.Join(target, "default.nix") == path
		}
		for _, child := range n.NamedChildren() {
			visit(child)
		}
	}
	visit(n)
	return found
}
