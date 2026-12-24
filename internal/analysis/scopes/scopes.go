// Package scopes builds a lexical scope tree and symbol table for a single
// parsed Nix file. It is a pure function of the syntax tree and forms the
// groundwork for diagnostics (unused bindings, bad inherit) and LSP features
// (go-to-definition, document highlights, document symbols).
//
// The analysis is intentionally total: malformed input and tree-sitter ERROR
// nodes must never panic. Constructs that cannot be understood are skipped, and
// whatever can be resolved is still resolved.
package scopes

import (
	"sort"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// ScopeKind classifies a lexical scope.
type ScopeKind uint8

const (
	// ScopeRoot is the synthetic file-level scope. It never holds bindings; it
	// exists so every real scope has a common ancestor and lookups terminate.
	ScopeRoot ScopeKind = iota
	// ScopeLet is a `let ... in` scope. Its bindings are mutually recursive and
	// visible in every binding value and in the body.
	ScopeLet
	// ScopeRecAttrs is a `rec { ... }` scope. Attribute names are visible to one
	// another's values. The legacy `let { ... }` is one too: Nix defines it as
	// `(rec { ... }).body`.
	ScopeRecAttrs
	// ScopeFunction is a function parameter scope (`x:` or `{ a, b }@args:`).
	ScopeFunction
	// ScopeWith is a `with expr;` scope. It introduces an untyped dynamic
	// environment: names not otherwise resolved inside its body are uncertain
	// rather than unresolved.
	ScopeWith
)

// String returns a stable label for a scope kind, used in diagnostics and tests.
func (k ScopeKind) String() string {
	switch k {
	case ScopeRoot:
		return "Root"
	case ScopeLet:
		return "Let"
	case ScopeRecAttrs:
		return "RecAttrs"
	case ScopeFunction:
		return "Function"
	case ScopeWith:
		return "With"
	default:
		return "Unknown"
	}
}

// BindingKind classifies how a name was introduced.
type BindingKind uint8

const (
	// LetBinding is a `let name = value;` binding.
	LetBinding BindingKind = iota
	// RecAttr is an attribute of a `rec { ... }` set, visible as a variable.
	RecAttr
	// Param is a simple function parameter (`x:`).
	Param
	// FormalParam is a destructured formal parameter (`{ a, b ? d }:`).
	FormalParam
	// AtPattern is the `@`-bound name of a formal set (`{ a }@args:`).
	AtPattern
	// InheritEntry is a name introduced by `inherit ...;` in a let or rec set.
	InheritEntry
	// AttrBinding is a plain attribute-set key. It is not a variable binding; it
	// is recorded only for document-symbol style consumers.
	AttrBinding
	// Builtin is a Nix global (builtins, import, true, map, ...). Builtin
	// bindings are synthesized on demand and shared by all references to a name.
	Builtin
)

// String returns a stable label for a binding kind, used in tests.
func (k BindingKind) String() string {
	switch k {
	case LetBinding:
		return "LetBinding"
	case RecAttr:
		return "RecAttr"
	case Param:
		return "Param"
	case FormalParam:
		return "FormalParam"
	case AtPattern:
		return "AtPattern"
	case InheritEntry:
		return "InheritEntry"
	case AttrBinding:
		return "AttrBinding"
	case Builtin:
		return "Builtin"
	default:
		return "Unknown"
	}
}

// Scope is one node of the lexical scope tree.
type Scope struct {
	Parent *Scope
	Range  syntax.Range
	// Bindings are the names this scope introduces into lexical scope. Plain
	// attribute-set keys are not listed here; they are recorded on File only.
	Bindings []*Binding
	// Env is the environment expression of a `with` scope, zero for other kinds.
	Env  syntax.Node
	Kind ScopeKind
}

// Variable is one name in one scope. It can have several definitions, because
// `a.b = 1; a.c = 2;` defines a single `a`.
type Variable struct {
	Defs []*Binding
	Refs []*Reference
}

// Binding is a named definition site. A large file has tens of thousands, so the
// small fields sit together at the end, where they share one word.
type Binding struct {
	// Name is the identifier introduced into scope. For an attribute path it is
	// the first path segment (`a` for `a.b.c = ...`).
	Name string
	// AttrPath is the full attribute-path text for attribute bindings
	// (`a.b.c`); it equals Name for plain identifiers.
	AttrPath string
	// NameRange is the range of Name in the source.
	NameRange syntax.Range
	// Value is the bound expression, or the default of a formal parameter. It is
	// zero when there is none.
	Value syntax.Node
	// entry is the binding, inherit or inherit_from node of a set entry.
	entry syntax.Node
	// DefScope is the scope the binding belongs to (nil for builtins' callers
	// need not care). For attribute bindings it is the enclosing lexical scope.
	DefScope *Scope
	// Var is the variable this binding defines, nil for a plain attribute key and
	// for a computed one.
	Var *Variable
	// Kind classifies how the name was introduced.
	Kind BindingKind
	// Dynamic reports a computed key (`${expr} = ...`). Dynamic bindings are
	// never resolved against.
	Dynamic bool
	// Dotted reports an attribute path of several segments: Value is then the
	// value of the whole path, not of Name.
	Dotted bool
}

// Unused reports whether a variable binding has no references. Attribute
// bindings and builtins are never considered unused.
func (b *Binding) Unused() bool {
	return b != nil && b.Var != nil && b.Kind != Builtin && len(b.Var.Refs) == 0
}

// Entry returns the binding, inherit or inherit_from node that defines b, zero
// for a parameter.
func (b *Binding) Entry() syntax.Node { return b.entry }

// Reference is a use of an identifier as an expression.
type Reference struct {
	Name  string
	Range syntax.Range
	// Scope is the innermost scope around the use.
	Scope *Scope
	// Target is the first definition of the resolved variable, or nil if the name
	// could not be resolved.
	Target *Binding
	// WithUncertain reports that the name was unresolved lexically but sits
	// inside one or more `with` scopes, so it may be provided dynamically.
	WithUncertain bool
	// FromInherit reports that this reference is the implied outer reference of a
	// bare `inherit name;` entry (shorthand for `name = name;`), rather than an
	// ordinary variable use. A bad-inherit diagnostic keys on this so it flags
	// only inherit sources, not every unresolved identifier.
	FromInherit bool
}

// File is the analysis result for one parsed file.
type File struct {
	// Dialect decides which names are globals.
	Dialect  dialect.Dialect
	Root     *Scope
	Scopes   []*Scope
	Bindings []*Binding
	// References are in source order.
	References []*Reference

	body   syntax.Node
	passed Passed // nil when nobody knows what the parameters stand for
	inputs Inputs
}

// BindingAt returns the binding whose name spans pos, or nil.
func (f *File) BindingAt(pos syntax.Position) *Binding {
	if f == nil {
		return nil
	}
	for _, b := range f.Bindings {
		if rangeContains(b.NameRange, pos) {
			return b
		}
	}
	return nil
}

// ReferenceAt returns the reference spanning pos, or nil.
func (f *File) ReferenceAt(pos syntax.Position) *Reference {
	if r := f.lastReference(pos); r != nil && positionLess(pos, r.Range.End) {
		return r
	}
	return nil
}

// lastReference returns the last reference starting at or before pos, or nil.
func (f *File) lastReference(pos syntax.Position) *Reference {
	if f == nil {
		return nil
	}
	after := sort.Search(len(f.References), func(i int) bool {
		return positionLess(pos, f.References[i].Range.Start)
	})
	if after == 0 {
		return nil
	}
	return f.References[after-1]
}

// UnusedBindings returns every variable binding that has no references. It is
// the raw input for an unused-binding diagnostic; the caller decides policy
// (for example, ignoring names that begin with an underscore).
func (f *File) UnusedBindings() []*Binding {
	if f == nil {
		return nil
	}
	var unused []*Binding
	for _, b := range f.Bindings {
		if b.Unused() {
			unused = append(unused, b)
		}
	}
	return unused
}

// childByKind returns the first named child of node with the given kind.
func childByKind(node syntax.Node, kind string) syntax.Node {
	for _, child := range node.NamedChildren() {
		if child.Kind() == kind {
			return child
		}
	}
	return syntax.Node{}
}

// rangeContains reports whether pos lies within the half-open range r.
func rangeContains(r syntax.Range, pos syntax.Position) bool {
	return !positionLess(pos, r.Start) && positionLess(pos, r.End)
}

// positionLess reports whether a is strictly before b.
func positionLess(a, b syntax.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Character < b.Character
}
