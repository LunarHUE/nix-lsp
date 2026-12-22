package server

import (
	"context"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/nixpkgs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// nixpkgsjump.go leads from a package, a library function or a NixOS option to
// its source in the nixpkgs that flake.lock pins.

// lookup finds one definition in a nixpkgs tree.
type lookup func(*nixpkgs.Source) (file string, r syntax.Range, ok bool)

// nixpkgsDefinition returns where nixpkgs defines what pos names, or nil when the
// pinned nixpkgs is not in the store. It opens the tree for every question, since
// opening costs a few file lookups and an open tree would hold nothing else. So a
// new lock and a source that appears later need no care.
func (h *Handler) nixpkgsDefinition(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	if !doc.isNix() || len(doc.state.Lock) == 0 {
		return nil, nil
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	find := h.nixpkgsLookup(doc, file, pos)
	if find == nil {
		return nil, nil
	}
	source, ok := h.pinnedNixpkgs(doc.state.Lock)
	if !ok || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	path, r, ok := find(source)
	if !ok || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &Location{URI: address(doc.snap, path).URI, Range: toProtocolRange(r)}, nil
}

// pinnedNixpkgs opens the root's nixpkgs input if Nix has fetched it.
func (h *Handler) pinnedNixpkgs(content []byte) (*nixpkgs.Source, bool) {
	lock, err := flake.ParseLock(content)
	if err != nil {
		return nil, false
	}
	node, ok := lock.Resolve("nixpkgs")
	if !ok || node.Locked == nil {
		return nil, false
	}
	root, ok := h.storePath(node.Locked.NarHash, "source")
	if !ok {
		return nil, false
	}
	return nixpkgs.Open(root)
}

// nixpkgsLookup says what to look for in nixpkgs for the name at pos, or nil.
func (h *Handler) nixpkgsLookup(doc *document, file *scopes.File, pos syntax.Position) lookup {
	base, names, selected := inheritFromTargetAt(doc.tree, pos)
	if !selected {
		base, names, selected = selectTargetAt(doc.tree, pos)
	}
	if data := h.options.Snapshot(); data != nil {
		path, _, ok := scopes.OptionPathAt(doc.tree, pos)
		// Any set can have a name like an option's. Only a module sets options.
		if ok && (selected || h.isModule(doc, pos)) {
			if option, _, ok := data.Index.LookupNearest(path); ok {
				if inHomeDirectory(doc) || otherModule(doc.tree, option.Loc) {
					return nil
				}
				return func(s *nixpkgs.Source) (string, syntax.Range, bool) { return s.Option(option.Loc, option.Declarations) }
			}
		}
	}
	if !selected {
		if base = nameAt(doc.tree, file, pos); base.IsZero() {
			return nil
		}
	}
	if path, ok := file.LibPath(base, names...); ok {
		return func(s *nixpkgs.Source) (string, syntax.Range, bool) { return s.Library(path) }
	}
	path, ok := file.PackagePath(base)
	if !ok || !callPackageFills(doc.tree, file, base, path) {
		return nil
	}
	path = append(path[:len(path):len(path)], names...)
	return func(s *nixpkgs.Source) (string, syntax.Range, bool) { return s.Package(path) }
}

// inHomeDirectory reports whether the names on the way to the file say that it is for
// Home Manager.
func inHomeDirectory(doc *document) bool {
	rel, _ := doc.state.Rel(doc.path)
	return slices.ContainsFunc(strings.Split(rel, "/"), func(name string) bool {
		switch strings.TrimSuffix(name, ".nix") {
		case "home", "homes", "home-manager", "home-modules", "homeModules", "homeManagerModules", "hm":
			return true
		}
		return false
	})
}

// otherModule reports whether an option of the module in tree is not the one that
// NixOS has at loc. Home Manager and others have options with the same names, and
// so has a module that declares the option itself.
func otherModule(tree *syntax.Tree, loc []string) bool {
	if _, ok := nixpkgs.Declaration(tree, loc); ok {
		return true
	}
	home := false
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "formal":
			home = home || n.ChildByFieldName("name").Text() == "osConfig"
		case "binding":
			home = home || setsHome(n)
		}
		return !home
	})
	return home
}

// setsHome reports whether a binding sets an option in `home`, which Home Manager
// has and NixOS has not.
func setsHome(binding syntax.Node) bool {
	names := binding.ChildByFieldName("attrpath").NamedChildren()
	if len(names) == 0 {
		return false
	}
	if first, _ := syntax.StaticName(names[0]); first == "config" {
		names = names[1:]
	}
	if len(names) == 0 {
		return false
	}
	first, _ := syntax.StaticName(names[0])
	if first != "home" || len(names) == 1 && binding.ChildByFieldName("expression").Kind() != "attrset_expression" {
		return false
	}
	for n := binding.Parent(); !n.IsZero(); n = n.Parent() {
		switch n.Kind() {
		case "let_expression":
			return false
		case "binding":
			return n.ChildByFieldName("attrpath").Text() == "config"
		}
	}
	return true
}

// nameAt returns the bare name at pos, or zero.
func nameAt(tree *syntax.Tree, file *scopes.File, pos syntax.Position) syntax.Node {
	ref := file.ReferenceAt(pos)
	if ref == nil {
		return syntax.Node{}
	}
	return tree.ExpressionSpanning(tree.OffsetAt(ref.Range.Start), tree.OffsetAt(ref.Range.End))
}

// callPackageFills reports whether an argument that starts path can come from
// callPackage, which calls the function that is the whole file. The caller of any
// other function passes what it likes.
func callPackageFills(tree *syntax.Tree, file *scopes.File, base syntax.Node, path []string) bool {
	ref := file.ReferenceAt(base.Range().Start)
	if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.FormalParam || len(path) == 0 || path[0] != ref.Name {
		return true
	}
	return ref.Target.DefScope.Range == syntax.Unwrap(tree.Body()).Range()
}
