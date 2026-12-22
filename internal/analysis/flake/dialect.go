package flake

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	// CodeFlakesOff notes that the current Nix does not read flakes.
	CodeFlakesOff = "flakes-off"
	// CodeUnavailableSelfAttr marks an attribute of inputs.self the current Nix
	// does not know.
	CodeUnavailableSelfAttr = "unavailable-self-attribute"
)

// DialectDiagnostics reports what d lacks to read this flake.nix. It reports
// nothing when the dialect is only a guess.
func DialectDiagnostics(d dialect.Dialect, tree *syntax.Tree, file *File) []syntax.Diagnostic {
	if tree == nil || file == nil {
		return nil
	}
	if lacks := d.Flakes(); !lacks.OK() {
		start := tree.Body().Range().Start
		end := start
		end.Character++
		return []syntax.Diagnostic{{
			Message: "reading flake.nix " + lacks.Reason, Range: syntax.Range{Start: start, End: end},
			Code: CodeFlakesOff, Severity: syntax.SeverityInformation,
		}}
	}
	lacks := d.SelfAttributes()
	if lacks.OK() {
		return nil
	}
	var diagnostics []syntax.Diagnostic
	for _, attr := range file.SelfAttributes {
		diagnostics = append(diagnostics, syntax.Diagnostic{
			Message: "inputs.self." + attr.Name + " " + lacks.Reason, Range: attr.Range,
			Code: CodeUnavailableSelfAttr, Severity: syntax.SeverityWarning,
		})
	}
	return diagnostics
}

// SelfAttribute is a `submodules` or `lfs` setting of the flake's own source.
type SelfAttribute struct {
	Name  string
	Range syntax.Range
}

// Features returns the experimental features that the flake's nixConfig turns on.
// The ones that make Nix read the flake in the first place are left out, because
// nixConfig comes too late for them.
func Features(tree *syntax.Tree) []string {
	var features []string
	add := func(path []string, value syntax.Node) {
		if len(path) != 1 || path[0] != "extra-experimental-features" && path[0] != "experimental-features" {
			return
		}
		value = unwrapParen(value)
		items := []syntax.Node{value}
		if value.Kind() == "list_expression" {
			items = value.NamedChildren()
		}
		for _, item := range items {
			text, _, _ := staticString(item)
			for _, name := range strings.Fields(text) {
				if name != "flakes" && name != "nix-command" {
					features = append(features, name)
				}
			}
		}
	}
	for _, entry := range childByKind(topLevelAttrset(tree), "binding_set").NamedChildren() {
		path, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
		if !ok || path[0] != "nixConfig" {
			continue
		}
		value := entry.ChildByFieldName("expression")
		add(path[1:], value)
		if len(path) > 1 {
			continue
		}
		for _, inner := range attrsetBindingSet(value).NamedChildren() {
			if path, ok := syntax.StaticPath(inner.ChildByFieldName("attrpath")); ok {
				add(path, inner.ChildByFieldName("expression"))
			}
		}
	}
	return features
}
