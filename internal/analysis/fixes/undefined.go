package fixes

import (
	"bytes"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxLooked bounds the undefined names looked at in one request. Each may take a
// search through the enclosing scopes and the file.
const maxLooked = 100

// Undefined returns the fixes for the undefined names in at: add an argument to
// the file's function, or write the package that has the command of that name.
// A name that a `with` may provide counts only when it is a command under
// `with pkgs`.
func Undefined(file *scopes.File, tree *syntax.Tree, at syntax.Range, names Names) []Fix {
	if file == nil || tree == nil {
		return nil
	}
	s := newSource(file, tree, at)
	u := &undefined{source: s, names: names, function: syntax.Unwrap(tree.Body()), left: maxFixes}
	looked := 0
	for _, ref := range file.References {
		if ref.Target != nil || !s.touches(ref.Range) {
			continue
		}
		if looked++; looked > maxLooked {
			break
		}
		if _, _, ok := file.Dialect.Global(ref.Name); ok {
			continue // a builtin this Nix lacks
		}
		u.reference(ref)
	}
	tree.Walk(func(n syntax.Node) bool {
		if u.left <= 0 || n.StartByte() > s.hi || n.EndByte() < s.lo {
			return false
		}
		u.selected(n)
		return true
	})
	return u.fixes
}

type undefined struct {
	*source
	names    Names
	function syntax.Node
	fixes    []Fix
	left     int
}

func (u *undefined) add(title, code string, r syntax.Range, edits ...edit.Edit) {
	if u.left--; u.left < 0 {
		return
	}
	if edits = sorted(edits); u.safe(edits) {
		u.fixes = append(u.fixes, Fix{Title: title, Code: code, Range: r, Edits: edits})
	}
}

func (u *undefined) reference(ref *scopes.Reference) {
	if u.left <= 0 {
		return
	}
	code := ""
	if ref.FromInherit {
		code = static.CodeBadInherit
	}
	if ref.WithUncertain {
		if !ref.FromInherit && underPkgs(ref.Scope) && !u.names.Known(ref.Name) {
			for _, attr := range u.names.Commands(ref.Name) {
				if !syntax.IsPlainAttr(attr) || lexical(ref.Scope, attr) {
					attr = "pkgs." + syntax.QuoteAttr(attr)
				}
				u.add("Use '"+attr+"'", "", ref.Range, u.replace(ref.Range, attr))
			}
		}
		return
	}

	slot, hasSlot := u.slot(ref)
	switch ref.Name {
	case "lib", "pkgs", "config":
		if hasSlot {
			u.add("Add argument '"+ref.Name+"'", code, ref.Range, slot.insert(ref.Name))
		}
		if ref.Name != "lib" {
			return
		}
		hasSlot = false
	}

	hasPkgs := !ref.FromInherit && lexical(ref.Scope, "pkgs")
	if u.names.Known(ref.Name) {
		if hasPkgs {
			attr := "pkgs." + syntax.QuoteAttr(ref.Name)
			u.add("Use '"+attr+"'", "", ref.Range, u.replace(ref.Range, attr))
		}
		if hasSlot && !slot.module {
			u.add("Add argument '"+ref.Name+"'", code, ref.Range, slot.insert(ref.Name))
		}
		return
	}
	if ref.FromInherit {
		return
	}
	for _, attr := range u.names.Commands(ref.Name) {
		switch {
		case hasPkgs:
			attr = "pkgs." + syntax.QuoteAttr(attr)
			u.add("Use '"+attr+"'", "", ref.Range, u.replace(ref.Range, attr))
		case !syntax.IsPlainAttr(attr):
		case lexical(ref.Scope, attr):
			u.add("Use '"+attr+"'", "", ref.Range, u.replace(ref.Range, attr))
		case hasSlot && !slot.module && !u.fromWith(attr):
			u.add("Use '"+attr+"' and add it as an argument", "", ref.Range, slot.insert(attr), u.replace(ref.Range, attr))
		}
	}
}

// selected offers the packages for `pkgs.rg` when no package is called rg.
func (u *undefined) selected(n syntax.Node) {
	if n.Kind() != "select_expression" {
		return
	}
	base := n.ChildByFieldName("expression")
	if base.Kind() != "variable_expression" || base.Text() != "pkgs" {
		return
	}
	attrs := n.ChildByFieldName("attrpath").NamedChildren()
	if len(attrs) == 0 || !u.touches(attrs[0].Range()) {
		return
	}
	name, ok := syntax.StaticName(attrs[0])
	if !ok || u.names.Known(name) {
		return
	}
	for _, attr := range u.names.Commands(name) {
		attr = syntax.QuoteAttr(attr)
		u.add("Use 'pkgs."+attr+"'", "", attrs[0].Range(), u.replace(attrs[0].Range(), attr))
	}
}

func (u *undefined) replace(r syntax.Range, text string) edit.Edit {
	return edit.Edit{Start: u.tree.OffsetAt(r.Start), End: u.tree.OffsetAt(r.End), Text: text}
}

// fromWith reports whether a `with` may provide name somewhere in the file, so
// that an argument of that name would take its place.
func (u *undefined) fromWith(name string) bool {
	return slices.ContainsFunc(u.file.References, func(ref *scopes.Reference) bool {
		return ref.Name == name && ref.WithUncertain
	})
}

// underPkgs reports whether every with around scope is `with pkgs` or `with
// lib`, and one is `with pkgs`.
func underPkgs(scope *scopes.Scope) bool {
	pkgs := false
	for ; scope != nil; scope = scope.Parent {
		if scope.Kind != scopes.ScopeWith {
			continue
		}
		switch scope.Env.Text() {
		case "pkgs":
			pkgs = true
		case "lib", "pkgs.lib":
		default:
			return false
		}
	}
	return pkgs
}

// slot is the place for one more formal.
type slot struct {
	at            int
	before, after string
	// module is set for the function of a NixOS module, which is not passed
	// packages.
	module bool
}

func (s slot) insert(name string) edit.Edit {
	return edit.Edit{Start: s.at, End: s.at, Text: s.before + name + s.after}
}

// slot returns the place to add ref.Name to the formals of the file's function.
func (u *undefined) slot(ref *scopes.Reference) (slot, bool) {
	formals := u.function.ChildByFieldName("formals")
	at := u.tree.OffsetAt(ref.Range.Start)
	if u.function.Kind() != "function_expression" || formals.IsZero() || formals.HasError() ||
		at < u.function.StartByte() || at >= u.function.EndByte() ||
		!syntax.IsPlainAttr(ref.Name) || u.fromWith(ref.Name) {
		return slot{}, false
	}
	var out slot
	var last syntax.Node
	for _, formal := range formals.NamedChildren() {
		if formal.Kind() != "formal" {
			continue
		}
		last = formal
		switch formal.ChildByFieldName("name").Text() {
		case "config", "options", "modulesPath":
			out.module = true
		}
	}
	if last.IsZero() {
		out.at = formals.StartByte() + 1
		if dots := formals.ChildByFieldName("ellipses"); !dots.IsZero() {
			out.at, out.after = dots.StartByte(), ", "
		} else if u.text[out.at] == ' ' {
			out.before = " "
		}
		return out, true
	}

	out.at, out.before = last.EndByte(), ", "
	prev := u.tokenAt(last.StartByte()) - 1
	next := u.tokenAt(last.EndByte())
	switch {
	case !u.startsLine(last.StartByte()) && u.isPunct(prev, ",") && u.startsLine(u.tokens()[prev].Start):
		out.before = u.indent(u.tokens()[prev].Start) + ", "
	case u.startsLine(last.StartByte()) && u.isPunct(next, ","):
		out.at, out.before, out.after = u.tokens()[next].End, u.indent(last.StartByte()), ","
	}
	return out, true
}

// indent returns the line break before the line that off is on, and the blanks
// that line starts with.
func (s *source) indent(off int) string {
	line := bytes.LastIndexByte(s.text[:off], '\n') + 1
	blanks := string(s.text[line:off])
	if line > 1 && s.text[line-2] == '\r' {
		return "\r\n" + blanks
	}
	return "\n" + blanks
}
