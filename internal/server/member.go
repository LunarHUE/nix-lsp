package server

import (
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// member.go follows names through the files of the workspace. scopes answers for one
// file, and stops at an import.

// maxImportHops bounds the files one question may read.
const maxImportHops = 8

// definitionPlace is a name in file that defines something.
type definitionPlace struct {
	path string
	file *scopes.File
	r    syntax.Range
}

func (p definitionPlace) location(doc *document) *Location {
	uri := doc.uri
	if p.path != doc.path {
		uri = address(doc.snap, p.path).URI
	}
	return &Location{URI: uri, Range: toProtocolRange(p.r)}
}

// imported returns the file that the path expr in the file at source leads to.
func (h *Handler) imported(ctx context.Context, snap *Snapshot, source string, expr syntax.Node) (string, *scopes.File) {
	ref, ok := imports.RefOf(expr)
	if !ok {
		return "", nil
	}
	return openImport(ctx, snap, h.keeper.Resolve(source, []imports.Ref{ref})[0])
}

func openImport(ctx context.Context, snap *Snapshot, target imports.Import) (string, *scopes.File) {
	file := snap.file(target.Path)
	if file == nil {
		return "", nil
	}
	names, err := file.Scopes(ctx)
	if err != nil {
		return "", nil
	}
	return target.Path, names
}

// member returns what defines name, a name in doc.
func (h *Handler) member(ctx context.Context, doc *document, file *scopes.File, name scopes.Name) (definitionPlace, bool) {
	at := definitionPlace{path: doc.path, file: file}
	target, ok := file.ResolveName(name)
	if !ok && len(name.Path) > 0 && file.Origin(name.Base).Kind == scopes.OriginUnknown {
		// `import ./x.nix // { }` and `f (import ./x.nix)` most likely have the names of
		// the only file in them.
		value := localValue(file, unwrapParens(name.Base))
		if edge, found, err := h.importWithin(ctx, doc, value.Range()); err == nil && found {
			if at.path, at.file = openImport(ctx, doc.snap, edge); at.file != nil {
				target, ok = at.file.ResolveTop(name.Path, scopes.AllArgs)
			}
		}
	}
	for range maxImportHops {
		if !ok || target.Import.Kind == scopes.OriginUnknown {
			at.r = target.Range
			return at, ok
		}
		if at.path, at.file = h.imported(ctx, doc.snap, at.path, target.Import.Expr); at.file == nil {
			break
		}
		target, ok = at.file.ResolveTop(target.Import.Rest, scopes.AllArgs)
	}
	return at, false
}

// memberHover describes a name in a set of the workspace.
func (h *Handler) memberHover(ctx context.Context, doc *document, file *scopes.File, pos syntax.Position) *Hover {
	if _, ok := file.PackageNameAt(doc.tree, pos); ok {
		return nil // packageHover knows its version
	}
	name, ok := scopes.NameAt(doc.tree, pos)
	if !ok {
		return nil
	}
	at, ok := h.member(ctx, doc, file, name)
	if !ok {
		return nil
	}
	symbol, ok := at.file.SymbolAt(at.r.End)
	if !ok || symbol.Definition() == nil {
		return nil
	}
	return wrapValueHover(renderBindingHover(symbol.Definition()), name.Range)
}

// importedNames returns the names in the set that o, an import in doc, leads to.
func (h *Handler) importedNames(ctx context.Context, doc *document, o scopes.Origin) []string {
	path := doc.path
	for range maxImportHops {
		if o.Kind != scopes.OriginImport {
			break
		}
		var file *scopes.File
		if path, file = h.imported(ctx, doc.snap, path, o.Expr); file == nil {
			return nil
		}
		o = file.TopOrigin(o.Rest, scopes.AllArgs)
	}
	return o.Names()
}
