package fixes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// unusedParameters offers to remove the @-name and the formals of fn that
// nothing uses.
func (s *source) unusedParameters(fn syntax.Node, try func(string, string, syntax.Range, func(*removal) bool)) {
	formals, atName := fn.ChildByFieldName("formals"), fn.ChildByFieldName("universal")
	if formals.IsZero() || formals.StartByte() > s.hi && atName.StartByte() > s.hi {
		return
	}
	unused := func(name syntax.Node) bool {
		b := s.bindingAt(name.StartByte())
		return b != nil && b.Unused() && len(b.Var.Defs) == 1 && !strings.HasPrefix(b.Name, "_")
	}
	if !atName.IsZero() {
		if !unused(atName) {
			// The set behind the name shows every formal, and callPackage passes
			// only those that are written down.
			return
		}
		if s.touches(atName.Range()) {
			try("Remove unused name '"+atName.Text()+"'", "", atName.Range(), func(r *removal) bool {
				return r.atName(formals, atName)
			})
		}
	}

	open := !formals.ChildByFieldName("ellipses").IsZero()
	var passed map[string]bool
	for _, formal := range formals.NamedChildren() {
		name := formal.ChildByFieldName("name")
		if formal.Kind() != "formal" || !s.touches(name.Range()) || !unused(name) {
			continue
		}
		if !open {
			if passed == nil {
				var known bool
				if passed, known = s.passed(fn); !known {
					return
				}
			}
			if passed[name.Text()] {
				continue
			}
		}
		try("Remove unused argument '"+name.Text()+"'", "", name.Range(), func(r *removal) bool {
			r.unref(formal.StartByte(), formal.EndByte())
			r.follow()
			return r.formal(formal)
		})
	}
}

// passed returns the names every caller of fn passes. It reports false when some
// caller may be unknown.
func (s *source) passed(fn syntax.Node) (map[string]bool, bool) {
	names := make(map[string]bool)
	outer := fn
	for outer.Parent().Kind() == "parenthesized_expression" {
		outer = outer.Parent()
	}
	parent := outer.Parent()
	if f, arg, ok := syntax.Application(parent); ok && f.StartByte() == outer.StartByte() && f.EndByte() == outer.EndByte() {
		return names, addPassed(names, arg)
	}
	if parent.Kind() != "binding" {
		return nil, false
	}
	b := s.bindingAt(parent.StartByte())
	if b == nil || b.Var == nil || b.Kind != scopes.LetBinding || b.Dotted || len(b.Var.Defs) != 1 || b.DefScope.Kind != scopes.ScopeLet {
		return nil, false
	}
	for _, ref := range b.Var.Refs {
		_, arg, ok := syntax.Application(s.callAt(s.tree.OffsetAt(ref.Range.Start)))
		if !ok || !addPassed(names, arg) {
			return nil, false
		}
	}
	return names, len(b.Var.Refs) > 0
}

// addPassed adds the names of a literal attribute set. It reports false for any
// other argument.
func addPassed(names map[string]bool, arg syntax.Node) bool {
	if arg.Kind() != "attrset_expression" && arg.Kind() != "rec_attrset_expression" {
		return false
	}
	for _, entry := range arg.Entries() {
		field, first := "attrs", false
		if entry.Kind() == "binding" {
			field, first = "attrpath", true
		}
		for _, attr := range entry.ChildByFieldName(field).NamedChildren() {
			name, ok := syntax.StaticName(attr)
			if !ok {
				return false
			}
			names[name] = true
			if first {
				break
			}
		}
	}
	return true
}

// atName removes the @ and the name on either side of formals.
func (r *removal) atName(formals, name syntax.Node) bool {
	e := edit.Edit{Start: formals.EndByte(), End: name.EndByte()}
	if name.StartByte() < formals.StartByte() {
		e = edit.Edit{Start: name.StartByte(), End: formals.StartByte()}
	}
	for i := r.tokenAt(e.Start); i < len(r.tokens()) && r.tokens()[i].Start < e.End; i++ {
		if r.isComment(i) {
			return false
		}
	}
	r.done = append(r.done, e)
	return true
}

// formal removes a formal with its comma. It gives up when a comment sits where
// it could belong to the formal on either side.
func (r *removal) formal(n syntax.Node) bool {
	own := r.withCommentsAbove(nodeSpan(n))
	behind := r.tokenAt(n.EndByte())
	next := r.nextCode(behind, 1)
	prev := r.nextCode(r.tokenAt(own.start)-1, -1)
	if prev != r.tokenAt(own.start)-1 && r.lineBreaks(r.tokens()[prev].End, r.tokens()[prev+1].Start) > 0 {
		return false
	}
	if r.isPunct(prev, ",") && r.startsLine(r.tokens()[prev].Start) && r.isComment(prev-1) && r.startsLine(r.tokens()[prev-1].Start) {
		return false // `# about n` above `, n`
	}
	if next != behind && !r.endsLine(r.tokens()[behind].End) ||
		next > behind+1 || next != behind && r.lineBreaks(n.EndByte(), r.tokens()[behind].Start) > 0 {
		return false
	}

	if !r.isPunct(next, ",") {
		// The last one. Its comma is the one before it.
		if next != behind {
			own.end = r.tokens()[behind].End
		}
		if r.isPunct(prev, ",") {
			if prev+1 != r.tokenAt(own.start) {
				return false
			}
			own.start = r.tokens()[prev-1].End
			r.done = append(r.done, edit.Edit{Start: own.start, End: own.end})
			return true
		}
		own = r.withBlanks(own, true, true)
		r.done = append(r.done, edit.Edit{Start: own.start, End: own.end})
		return true
	}

	own.end = r.tokens()[next].End
	if r.isPunct(next+1, "}") {
		own = r.withBlanks(own, false, true)
		r.done = append(r.done, edit.Edit{Start: own.start, End: own.end})
		return true
	}
	own = r.withCommentBehind(own)
	follow := r.tokenAt(own.end)
	if r.isComment(follow) && r.lineBreaks(own.end, r.tokens()[follow].Start) == 0 {
		return false
	}
	r.done = append(r.done, edit.Edit{Start: own.start, End: r.tokens()[follow].Start})
	return true
}

// lexical reports whether scope sees a binding of name, builtins aside.
func lexical(scope *scopes.Scope, name string) bool {
	for ; scope != nil; scope = scope.Parent {
		if slices.ContainsFunc(scope.Bindings, func(b *scopes.Binding) bool { return b.Name == name }) {
			return true
		}
	}
	return false
}
