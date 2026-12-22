package mistakes

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// overlay reports `final: prev: { firefox = final.firefox.override { }; }`.
// final.firefox is the very attribute being defined, so Nix never finishes.
func (c *checker) overlay(outer syntax.Node) {
	final := outer.ChildByFieldName("universal")
	inner := parens(outer.ChildByFieldName("body"))
	prev := inner.ChildByFieldName("universal")
	if final.IsZero() || prev.IsZero() || inner.Kind() != "function_expression" ||
		!outer.ChildByFieldName("formals").IsZero() || !inner.ChildByFieldName("formals").IsZero() ||
		!c.isOverlay(outer) {
		return
	}
	for _, entry := range syntax.Unwrap(inner.ChildByFieldName("body")).Entries() {
		c.steps++
		names, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
		if !ok || len(names) != 1 || entry.HasError() {
			continue
		}
		function, args := head(parens(entry.ChildByFieldName("expression")))
		if args == 0 || function.Kind() != "select_expression" || !function.ChildByFieldName("default").IsZero() {
			continue
		}
		path, ok := syntax.StaticPath(function.ChildByFieldName("attrpath"))
		if !ok || len(path) != 2 || path[0] != names[0] || !strings.HasPrefix(path[1], "override") {
			continue
		}
		base := function.ChildByFieldName("expression")
		if base.Kind() != "variable_expression" {
			continue
		}
		ref := c.file.ReferenceAt(base.Range().Start)
		if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.Param || ref.Target.NameRange != final.Range() {
			continue
		}
		var edits []edit.Edit
		old, new := base.Text(), prev.Text()
		if visible(ref.Scope, prev) {
			edits = []edit.Edit{{Start: base.StartByte(), End: base.EndByte(), Text: new}}
		}
		c.report(base.Range(), CodeOverlaySelfReference,
			"`"+old+"."+names[0]+"` is the package this line defines, so this never finishes. Use `"+new+"."+names[0]+"`, the package from before this overlay.",
			syntax.SeverityError, "Use `"+new+"."+names[0]+"`", edits)
	}
}

// visible reports whether the parameter param is what its name means in scope.
func visible(scope *scopes.Scope, param syntax.Node) bool {
	for s := scope; s != nil; s = s.Parent {
		for _, b := range s.Bindings {
			if b.Name == param.Text() {
				return b.NameRange == param.Range()
			}
		}
	}
	return false
}

// isOverlay reports whether nixpkgs or a flake will call function as an overlay:
// it is an element of a list named overlays, or the value of `overlay` or
// `overlays.<name>`.
func (c *checker) isOverlay(function syntax.Node) bool {
	n := function
	for n.Parent().Kind() == "parenthesized_expression" {
		c.steps++
		n = n.Parent()
	}
	inList := n.Parent().Kind() == "list_expression"
	if inList {
		n = n.Parent()
	}
	path, ok := c.path(n)
	if !ok {
		return false
	}
	last := len(path) - 1
	if inList {
		return path[last] == "overlays"
	}
	return path[last] == "overlay" || last > 0 && path[last-1] == "overlays"
}
