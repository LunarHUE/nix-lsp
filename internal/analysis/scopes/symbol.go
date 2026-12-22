package scopes

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// Symbol is the identifier under a cursor: a use of a name, a definition of one,
// or both at once for an entry of `inherit x;`.
type Symbol struct {
	Ref     *Reference
	Binding *Binding
}

// SymbolAt returns the identifier spanning pos. Editors also leave the caret just
// after an identifier, so one that ends at pos counts when none spans it.
func (f *File) SymbolAt(pos syntax.Position) (Symbol, bool) {
	if f == nil {
		return Symbol{}, false
	}
	ref, binding := f.ReferenceAt(pos), f.BindingAt(pos)
	if ref == nil && binding == nil {
		if last := f.lastReference(pos); last != nil && last.Range.End == pos {
			ref = last
		}
		for _, b := range f.Bindings {
			if b.NameRange.End == pos {
				binding = b
				break
			}
		}
	}
	if ref != nil && binding != nil && ref.Range != binding.NameRange {
		binding = nil // a use inside a computed name, as in `${x} = 1;`
	}
	return Symbol{Ref: ref, Binding: binding}, ref != nil || binding != nil
}

// Range returns the range of the identifier itself.
func (s Symbol) Range() syntax.Range {
	if s.Ref != nil {
		return s.Ref.Range
	}
	return s.Binding.NameRange
}

// Definition returns the binding the identifier stands for: what a use resolves
// to, or the definition itself. It is nil for a global and an unresolved name.
func (s Symbol) Definition() *Binding {
	b := s.Binding
	if s.Ref != nil {
		b = s.Ref.Target
	}
	if b == nil || b.Kind == Builtin {
		return nil
	}
	return b
}

// Occurrences returns every definition and every use of the symbol's variable.
// An inherit entry joins two variables, the outer one it uses and the one it
// defines, and yields those of both, counting the entry itself as a use.
func (s Symbol) Occurrences() (defs []*Binding, refs []*Reference) {
	used := s.Ref != nil && s.Ref.Target != nil
	if used {
		outer := s.Ref.Target
		if outer.Kind != Builtin {
			defs = append(defs, outer.Var.Defs...)
		}
		refs = append(refs, outer.Var.Refs...)
	}
	if s.Binding == nil {
		return defs, refs
	}
	own := []*Binding{s.Binding}
	if v := s.Binding.Var; v != nil {
		own = v.Defs
		refs = append(refs, v.Refs...)
	}
	for _, b := range own {
		if b != s.Binding || !used {
			defs = append(defs, b)
		}
	}
	return defs, refs
}
