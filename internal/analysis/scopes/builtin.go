package scopes

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// IsBuiltins reports whether the value of expr is the `builtins` set.
func (f *File) IsBuiltins(expr syntax.Node) bool {
	o := f.Origin(expr)
	return o.Kind == OriginGlobal && o.Name == "builtins"
}

// BuiltinUse is a builtin named somewhere in a file.
type BuiltinUse struct {
	Builtin *dialect.Builtin
	// Name is how code reaches it, such as `builtins.warn` or `map`.
	Name  string
	Range syntax.Range
}

// BuiltinAt returns the builtin named at pos, including one of another release.
func (f *File) BuiltinAt(tree *syntax.Tree, pos syntax.Position) (BuiltinUse, bool) {
	if symbol, ok := f.SymbolAt(pos); ok && symbol.Ref != nil {
		ref := symbol.Ref
		b, _, known := f.Dialect.Global(ref.Name)
		known = known && (ref.Target == nil && !ref.WithUncertain || ref.Target != nil && ref.Target.Kind == Builtin)
		if known {
			return BuiltinUse{b, ref.Name, ref.Range}, true
		}
	}
	attr := deepestTouching(tree, pos)
	name, ok := syntax.StaticName(attr)
	b, known := dialect.LookupBuiltin(name)
	if !ok || !known {
		return BuiltinUse{}, false
	}
	use := BuiltinUse{b, "builtins." + name, attr.Range()}
	list := attr.Parent()
	switch parent := list.Parent(); parent.Kind() {
	case "select_expression":
		// Only the first segment is an attribute of the base.
		first := list.NamedChildren()
		return use, list.Kind() == "attrpath" && first[0].Range() == attr.Range() &&
			f.IsBuiltins(parent.ChildByFieldName("expression"))
	case "inherit_from":
		return use, f.IsBuiltins(parent.ChildByFieldName("expression"))
	}
	return BuiltinUse{}, false
}
