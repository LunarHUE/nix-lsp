package scopes

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// This file is the scope analysis in its plainest form: one recursive function
// per construct, one allocation per object. TestAnalyzeMatchesPlain holds
// AnalyzeIn to it.

// plainAnalyzer carries mutable state during a single Analyze call.
type plainAnalyzer struct {
	file     *File
	vars     map[*Scope]map[string]*Variable
	builtins map[string]*Binding
}

// analyzePlainly returns the analysis of tree.
func analyzePlainly(d dialect.Dialect, tree *syntax.Tree) *File {
	file := &File{Dialect: d}
	root := &Scope{Kind: ScopeRoot}
	file.Root = root
	file.Scopes = append(file.Scopes, root)

	if tree == nil {
		return file
	}
	rootNode := tree.Root()
	root.Range = rootNode.Range()
	file.body = tree.Body()

	a := &plainAnalyzer{file: file, vars: map[*Scope]map[string]*Variable{}, builtins: map[string]*Binding{}}
	// The source_code node wraps a single top-level expression. Walk each of its
	// named children so ERROR wrappers at the top level degrade gracefully.
	for _, child := range rootNode.NamedChildren() {
		a.walk(child, root)
	}
	return file
}

// walk analyzes an expression node under the lexical environment scope.
func (a *plainAnalyzer) walk(node syntax.Node, scope *Scope) {
	if node.IsZero() {
		return
	}

	switch node.Kind() {
	case "variable_expression":
		a.recordReference(node.View(), node, scope, false)
		return
	case "let_expression":
		a.walkBindingContainer(node, scope, ScopeLet)
		return
	case "rec_attrset_expression", "let_attrset_expression":
		a.walkBindingContainer(node, scope, ScopeRecAttrs)
		return
	case "attrset_expression":
		a.walkAttrset(node, scope)
		return
	case "function_expression":
		a.walkFunction(node, scope)
		return
	case "with_expression":
		a.walkWith(node, scope)
		return
	}

	// Default: recurse into children with the same scope. This covers ordinary
	// expressions as well as ERROR nodes, so malformed input still resolves what
	// it can.
	for _, child := range node.NamedChildren() {
		a.walk(child, scope)
	}
}

// walkWith handles `with environment; body`.
func (a *plainAnalyzer) walkWith(node syntax.Node, scope *Scope) {
	// The environment is evaluated in the outer scope, before the with takes
	// effect.
	a.walk(node.ChildByFieldName("environment"), scope)

	withScope := a.newScope(ScopeWith, scope, node.Range())
	withScope.Env = node.ChildByFieldName("environment")
	a.walk(node.ChildByFieldName("body"), withScope)
}

// walkFunction handles `x: body`, `{ a, b ? d }: body`, and `@`-patterns.
func (a *plainAnalyzer) walkFunction(node syntax.Node, scope *Scope) {
	fnScope := a.newScope(ScopeFunction, scope, node.Range())

	universal := node.ChildByFieldName("universal")
	formals := node.ChildByFieldName("formals")

	var defaults []syntax.Node
	if !formals.IsZero() {
		// A formal set. The `universal` name, if any, is the @-pattern binding.
		for _, formal := range formals.NamedChildren() {
			if formal.Kind() != "formal" {
				continue
			}
			def := formal.ChildByFieldName("default")
			if name := formal.ChildByFieldName("name"); !name.IsZero() {
				a.defineParam(fnScope, FormalParam, name, def)
			}
			if !def.IsZero() {
				defaults = append(defaults, def)
			}
		}
		if !universal.IsZero() {
			a.defineParam(fnScope, AtPattern, universal, syntax.Node{})
		}
	} else if !universal.IsZero() {
		// A simple parameter (`x:`).
		a.defineParam(fnScope, Param, universal, syntax.Node{})
	}

	// Defaults are evaluated in the parameter scope, so they may reference
	// sibling formals and the @-pattern name. Bindings are already in place.
	for _, def := range defaults {
		a.walk(def, fnScope)
	}
	a.walk(node.ChildByFieldName("body"), fnScope)
}

// walkBindingContainer handles let, legacy let and rec attribute sets, whose names are
// visible as variables in every value.
func (a *plainAnalyzer) walkBindingContainer(node syntax.Node, scope *Scope, kind ScopeKind) {
	newScope := a.newScope(kind, scope, node.Range())
	set := childByKind(node, "binding_set")
	bindingKind := LetBinding
	if kind == ScopeRecAttrs {
		bindingKind = RecAttr
	}
	// The value scope and definition scope are the new scope: names are mutually
	// recursive. Inherit sources refer to the parent scope.
	a.walkBindingSet(set, newScope, newScope, scope, bindingKind)
	a.walk(node.ChildByFieldName("body"), newScope)
}

// walkAttrset handles a plain `{ ... }` set. Keys are attribute bindings, not
// variables, and values are evaluated in the enclosing scope.
func (a *plainAnalyzer) walkAttrset(node syntax.Node, scope *Scope) {
	set := childByKind(node, "binding_set")
	// defScope == valueScope == inheritScope == the enclosing scope: nothing new
	// enters lexical scope.
	a.walkBindingSet(set, scope, scope, scope, AttrBinding)
}

// walkBindingSet processes the entries of a binding_set.
//
//	defScope     - scope that receives variable bindings (nil-safe)
//	valueScope   - scope used to resolve binding values
//	inheritScope - scope used to resolve bare `inherit name;` sources
//	kind         - binding kind for plain `name = value;` entries
//
// It runs in two passes so that forward references within a recursive scope
// resolve: every name is defined before any value is walked.
func (a *plainAnalyzer) walkBindingSet(set syntax.Node, defScope, valueScope, inheritScope *Scope, kind BindingKind) {
	if set.IsZero() {
		return
	}
	entries := set.NamedChildren()

	// Pass 1: define every name.
	for _, entry := range entries {
		switch entry.Kind() {
		case "binding":
			a.definePlainBinding(entry, defScope, kind)
		case "inherit", "inherit_from":
			a.defineInherit(entry, defScope, kind)
		}
	}

	// Pass 2: walk values and inherit sources now that all names exist.
	for _, entry := range entries {
		switch entry.Kind() {
		case "binding":
			a.walkPlainBindingValue(entry, valueScope)
		case "inherit":
			a.walkBareInherit(entry, inheritScope)
		case "inherit_from":
			// The inherited names take their values from the source expression, so
			// they imply no outer references of their own.
			a.walk(entry.ChildByFieldName("expression"), valueScope)
		}
	}
}

// definePlainBinding records a `name = value;` (or `a.b.c = value;`) binding.
func (a *plainAnalyzer) definePlainBinding(entry syntax.Node, defScope *Scope, kind BindingKind) {
	attrpath := entry.ChildByFieldName("attrpath")
	attrs := attrpath.NamedChildren()
	if len(attrs) == 0 {
		return
	}
	name, static := syntax.StaticName(attrs[0])
	if !static {
		name = attrs[0].View()
	}
	a.define(&Binding{
		Name:      name,
		NameRange: attrs[0].Range(),
		AttrPath:  attrpath.View(),
		Kind:      kind,
		DefScope:  defScope,
		Dynamic:   !static,
		Dotted:    len(attrs) > 1,
		Value:     entry.ChildByFieldName("expression"),
		entry:     entry,
	})
}

// walkPlainBindingValue resolves the value expression and any interpolated key.
func (a *plainAnalyzer) walkPlainBindingValue(entry syntax.Node, valueScope *Scope) {
	// Dynamic keys such as `${x}` contain their own references.
	attrpath := entry.ChildByFieldName("attrpath")
	for _, attr := range attrpath.NamedChildren() {
		if attr.Kind() != "identifier" {
			a.walk(attr, valueScope)
		}
	}
	a.walk(entry.ChildByFieldName("expression"), valueScope)
}

// defineInherit records the names of `inherit a b;` or `inherit (e) a b;`.
func (a *plainAnalyzer) defineInherit(entry syntax.Node, defScope *Scope, kind BindingKind) {
	bindingKind := InheritEntry
	if kind == AttrBinding {
		bindingKind = AttrBinding
	}
	attrs := entry.ChildByFieldName("attrs")
	for _, attr := range attrs.NamedChildren() {
		name, ok := syntax.StaticName(attr)
		if !ok {
			continue
		}
		a.define(&Binding{
			Name:      name,
			NameRange: attr.Range(),
			AttrPath:  name,
			Kind:      bindingKind,
			DefScope:  defScope,
			entry:     entry,
		})
	}
}

// walkBareInherit records the outer references implied by `inherit a b;`. Each
// inherited name is shorthand for `a = a;`, whose right-hand side resolves in
// the scope enclosing this binding set.
func (a *plainAnalyzer) walkBareInherit(entry syntax.Node, inheritScope *Scope) {
	attrs := entry.ChildByFieldName("attrs")
	for _, attr := range attrs.NamedChildren() {
		if name, ok := syntax.StaticName(attr); ok {
			a.recordReference(name, attr, inheritScope, true)
		}
	}
}

// defineParam records a function parameter.
func (a *plainAnalyzer) defineParam(scope *Scope, kind BindingKind, ident, value syntax.Node) {
	name := ident.View()
	a.define(&Binding{
		Name:      name,
		NameRange: ident.Range(),
		AttrPath:  name,
		Kind:      kind,
		DefScope:  scope,
		Value:     value,
	})
}

// define records b on the file and, when it introduces a variable, in its scope.
func (a *plainAnalyzer) define(b *Binding) {
	a.file.Bindings = append(a.file.Bindings, b)
	if b.Dynamic || b.Kind == AttrBinding {
		return
	}
	scope := b.DefScope
	scope.Bindings = append(scope.Bindings, b)
	if a.vars[scope] == nil {
		a.vars[scope] = make(map[string]*Variable)
	}
	v := a.vars[scope][b.Name]
	if v == nil {
		v = &Variable{}
		a.vars[scope][b.Name] = v
	}
	v.Defs = append(v.Defs, b)
	b.Var = v
}

// recordReference resolves node as a use of name and records the reference.
func (a *plainAnalyzer) recordReference(name string, node syntax.Node, scope *Scope, fromInherit bool) {
	if name == "" {
		return
	}
	v, uncertain := a.resolve(scope, name)
	ref := &Reference{
		Name:          name,
		Range:         node.Range(),
		Scope:         scope,
		WithUncertain: uncertain,
		FromInherit:   fromInherit,
	}
	a.file.References = append(a.file.References, ref)
	if v != nil {
		ref.Target = v.Defs[0]
		v.Refs = append(v.Refs, ref)
	}
}

// resolve looks name up lexically from scope outward. A lexical binding always
// wins (innermost first, so shadowing works). Failing that, a builtin resolves.
// Otherwise the name is unresolved, and uncertain iff any enclosing scope is a
// `with`.
func (a *plainAnalyzer) resolve(scope *Scope, name string) (v *Variable, withUncertain bool) {
	sawWith := false
	for s := scope; s != nil; s = s.Parent {
		if s.Kind == ScopeWith {
			sawWith = true
			continue
		}
		if v := a.vars[s][name]; v != nil {
			return v, false
		}
	}
	if b := a.builtin(name); b != nil {
		return b.Var, false
	}
	return nil, sawWith
}

// builtin returns a shared binding for a Nix global, or nil if name is not one.
func (a *plainAnalyzer) builtin(name string) *Binding {
	if b, ok := a.builtins[name]; ok {
		return b
	}
	if _, lacks, ok := a.file.Dialect.Global(name); !ok || !lacks.OK() {
		return nil
	}
	b := &Binding{Name: name, AttrPath: name, Kind: Builtin, DefScope: a.file.Root}
	b.Var = &Variable{Defs: []*Binding{b}}
	a.builtins[name] = b
	return b
}

// newScope creates a scope, links it, and registers it on the file.
func (a *plainAnalyzer) newScope(kind ScopeKind, parent *Scope, r syntax.Range) *Scope {
	s := &Scope{Kind: kind, Parent: parent, Range: r}
	a.file.Scopes = append(a.file.Scopes, s)
	return s
}
