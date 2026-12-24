package scopes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// inputs.go finds which input of the flake a package set is from. A flake can have
// several nixpkgs, each with its own versions.

// OtherNixpkgs is the Origin.Input of a package set when nobody knows whose it is.
const OtherNixpkgs = "?"

// Inputs is what another package knows about the flake that a file is in.
type Inputs struct {
	// Own is set for its flake.nix, where the arguments of outputs are the inputs.
	Own bool
	// Nixpkgs reports whether an input is a nixpkgs, so that importing it gives a
	// package set. The name is as in Origin.Input.
	Nixpkgs func(input string) bool
}

// WithInputs is WithPassed for the inputs of the flake.
func (f *File) WithInputs(inputs Inputs) *File {
	if f == nil {
		return nil
	}
	with := *f
	with.inputs = inputs
	return &with
}

// inputOf returns the input that the attribute at path of expr is, in the form of
// Origin.Input.
func (w *originWalker) inputOf(expr syntax.Node, path []string) string {
	if w.fuel--; w.fuel <= 0 {
		return OtherNixpkgs
	}
	expr = syntax.Unwrap(expr)
	for expr.Kind() == "select_expression" {
		more, ok := syntax.StaticPath(expr.ChildByFieldName("attrpath"))
		if !ok || !expr.ChildByFieldName("default").IsZero() {
			return OtherNixpkgs
		}
		path = slices.Concat(more, path)
		expr = syntax.Unwrap(expr.ChildByFieldName("expression"))
	}
	if expr.Kind() != "variable_expression" {
		return OtherNixpkgs
	}
	r := w.file.lastReference(expr.Range().Start)
	if r == nil {
		return OtherNixpkgs
	}
	names := append([]string{r.Name}, path...)
	if b := r.Target; b != nil {
		switch b.Kind {
		case InheritEntry:
			if source := b.InheritSource(); !source.IsZero() {
				return w.inputOf(source, names)
			}
			return OtherNixpkgs
		case LetBinding, RecAttr:
			switch syntax.Unwrap(b.Value).Kind() {
			case "variable_expression", "select_expression":
				return w.inputOf(b.Value, path)
			}
			return usualNixpkgs(names)
		case Param, AtPattern:
			if w.takesInputs(b) {
				names[0] = "inputs"
			}
		case FormalParam:
			if w.takesInputs(b) && r.Name != "self" {
				names = append([]string{"inputs"}, names...)
			}
		}
	}
	if len(names) > 1 && names[0] == "self" && names[1] == "inputs" {
		names = names[1:]
	}
	var input []string
	for rest := names; len(rest) > 0; rest = rest[2:] {
		if len(rest) == 1 || rest[0] != "inputs" {
			return usualNixpkgs(names)
		}
		input = append(input, rest[1])
	}
	if len(input) == 1 && input[0] == "nixpkgs" {
		return ""
	}
	return strings.Join(input, "/")
}

// usualNixpkgs takes something called nixpkgs for the one of the project, unless it
// comes from the inputs of something else.
func usualNixpkgs(names []string) string {
	if names[len(names)-1] == "nixpkgs" && !slices.Contains(names, "inputs") {
		return ""
	}
	return OtherNixpkgs
}

// takesInputs reports whether b is an argument of the outputs of a flake.nix.
func (w *originWalker) takesInputs(b *Binding) bool {
	if !w.file.inputs.Own || b.DefScope == nil {
		return false
	}
	_, outputs, _ := w.step(attrsetOrigin(syntax.Unwrap(w.file.body)).set, "outputs")
	return !outputs.Expr.IsZero() && outputs.Expr.Range() == b.DefScope.Range
}

// imported returns the package set that the import of expr gives, which is unknown if it
// is no nixpkgs.
func (w *originWalker) imported(expr syntax.Node) Origin {
	if expr.Kind() == "spath_expression" {
		if w.isNixpkgs(expr) {
			return Origin{Kind: OriginPackages}
		}
		return Origin{}
	}
	input := w.inputOf(expr, nil)
	if w.isNixpkgs(expr) || input != "" && input != OtherNixpkgs && w.file.inputs.Nixpkgs != nil && w.file.inputs.Nixpkgs(input) {
		return Origin{Kind: OriginPackages, Input: input}
	}
	return Origin{}
}
