package drvattrs

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// builder.go decides which nixpkgs function an expression is. A single file rarely
// proves it, so names are trusted unless the file gives them another meaning.

// maxHops limits how many local definitions are followed.
const maxHops = 16

type finder struct {
	tree *syntax.Tree
	file *scopes.File
}

// builder returns the builder that function is. set is the literal argument, which
// may be the result of so many functions.
func (f finder) builder(function, set syntax.Node, functions int) string {
	for function.Kind() == "parenthesized_expression" {
		function = function.ChildByFieldName("expression")
	}
	if function.Kind() == "select_expression" {
		switch lastName(function) {
		case "overrideAttrs": // old: { } or final: prev: { }
			if functions <= 2 {
				return "overrideAttrs"
			}
		case "overridePythonAttrs":
			if functions <= 1 {
				return "buildPythonPackage"
			}
		}
	}
	if functions > 1 {
		return ""
	}
	// runCommand takes a name before its set.
	inner, _, second := syntax.Application(function)
	if second {
		function = inner
	}
	names, guess, ok := f.names(function, maxHops)
	if !ok || guess {
		return ""
	}
	name, bare, base := names[len(names)-1], len(names) == 1, ""
	if !bare {
		base = strings.ToLower(names[len(names)-2])
	}
	builder := canonical(name)
	if second != (builder == "runCommand") {
		return ""
	}
	switch {
	case bare && builder == "mkDerivation":
		// Haskell packages take a mkDerivation of their own. It needs a license next
		// to the name, where stdenv has it in meta.
		if attr, _ := attrset.Of(set).Lookup([]string{"license"}); attr != nil {
			return ""
		}
	case bare:
	case builder == "mkDerivation":
		if !strings.Contains(base, "stdenv") && base != "libsforqt5" && base != "qt5" {
			return ""
		}
	case builder == "buildRustPackage" && strings.Contains(base, "rust"):
	case !isPackageSet(base):
		return ""
	}
	return builder
}

// isPackageSet goes by the lower-case name. An empty one is a value that has no
// name, such as an import.
func isPackageSet(name string) bool {
	switch name {
	case "", "final", "prev", "self", "super", "ps":
		return true
	}
	return strings.Contains(name, "pkgs") || strings.Contains(name, "packages")
}

// names returns the dotted name that n goes by, following local definitions. An
// empty name stands for a value without one. guess reports that the last name is
// only what this file calls some value that cannot be followed. ok is false when
// the value is written in this file, or is a builtin.
func (f finder) names(n syntax.Node, hops int) (names []string, guess, ok bool) {
	n = syntax.Unwrap(n)
	if hops == 0 || n.IsZero() {
		return nil, false, false
	}
	switch o := f.file.Origin(n); o.Kind {
	case scopes.OriginPackages:
		if o.Args == 0 {
			return append([]string{"pkgs"}, o.Rest...), false, true
		}
	case scopes.OriginValue, scopes.OriginGlobal:
		return nil, false, false
	}
	switch n.Kind() {
	case "variable_expression":
		return f.variable(n, hops)
	case "select_expression":
		base, _, ok := f.names(n.ChildByFieldName("expression"), hops-1)
		if !ok {
			return nil, false, false
		}
		if !n.ChildByFieldName("default").IsZero() {
			return []string{""}, true, true
		}
		for _, attr := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
			name, _ := attr.Static() // empty when computed, as in ${system}
			base = append(base, name)
		}
		return base, base[len(base)-1] == "", true
	case "apply_expression":
		function := n.ChildByFieldName("function")
		switch lastName(function) {
		case "override", "overrideAttrs":
			if function.Kind() == "select_expression" {
				names, guess, ok = f.names(function, hops-1)
				if ok && len(names) > 1 {
					return names[:len(names)-1], guess, true
				}
				return nil, false, false
			}
		}
		if inner, _, ok := syntax.Application(function); ok && lastName(inner) == "overrideCC" {
			return []string{"stdenv"}, false, true
		}
	case "attrset_expression", "rec_attrset_expression", "let_attrset_expression", "function_expression",
		"list_expression", "string_expression", "indented_string_expression":
		return nil, false, false
	}
	return []string{""}, true, true
}

func (f finder) variable(n syntax.Node, hops int) (names []string, guess, ok bool) {
	name := n.Text()
	ref := f.file.ReferenceAt(n.Range().Start)
	for ; hops > 0 && ref != nil; hops-- {
		b := ref.Target
		if b == nil {
			// fetchurl is also a builtin, and the innermost with wins.
			if name == "fetchurl" && ref.WithUncertain {
				if env := f.file.WithOrigins(ref); len(env) > 0 && env[0].Kind == scopes.OriginGlobal {
					return nil, false, false
				}
			}
			return []string{name}, false, true
		}
		switch b.Kind {
		case scopes.Param, scopes.FormalParam:
			return []string{name}, false, true
		case scopes.InheritEntry:
			if source := f.inheritSource(b); !source.IsZero() {
				base, _, ok := f.names(source, hops-1)
				return append(base, name), false, ok
			}
			// `inherit x;` means the x outside.
			if outer := f.file.ReferenceAt(b.NameRange.Start); outer != ref {
				ref = outer
				continue
			}
			return nil, false, false
		case scopes.LetBinding, scopes.RecAttr:
			if b.Dotted {
				return nil, false, false
			}
			names, guess, ok = f.names(b.Value, hops-1)
			if ok && names[len(names)-1] == "" {
				return []string{name}, true, true
			}
			return names, guess, ok
		}
		return nil, false, false
	}
	return nil, false, false
}

// inheritSource returns x for a name from `inherit (x) name;`.
func (f finder) inheritSource(b *scopes.Binding) syntax.Node {
	n := nodeAt(f.tree, f.tree.OffsetAt(b.NameRange.Start))
	for !n.IsZero() && n.Kind() != "inherit_from" && n.Kind() != "binding_set" {
		n = n.Parent()
	}
	if n.Kind() != "inherit_from" {
		return syntax.Node{}
	}
	return n.ChildByFieldName("expression")
}

// lastName is the name of a variable or of the last attribute selected.
func lastName(n syntax.Node) string {
	switch n.Kind() {
	case "variable_expression":
		return n.Text()
	case "select_expression":
		if path, ok := syntax.StaticPath(n.ChildByFieldName("attrpath")); ok {
			return path[len(path)-1]
		}
	}
	return ""
}
