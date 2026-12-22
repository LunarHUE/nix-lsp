package fixes

import (
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Unused returns the fixes that remove unused, duplicate and empty code in at.
// A file with a syntax error gets none, because the text the parser could not
// read may use the binding.
func Unused(file *scopes.File, tree *syntax.Tree, at syntax.Range) []Fix {
	if file == nil || tree == nil || tree.Root().HasError() {
		return nil
	}
	s := newSource(file, tree, at)
	var fixes []Fix
	left := maxFixes
	try := func(title, code string, r syntax.Range, build func(*removal) bool) {
		if left--; left < 0 {
			return
		}
		removed := s.newRemoval()
		if !build(removed) {
			return
		}
		if edits := removed.edits(); s.safe(edits) {
			fixes = append(fixes, Fix{Title: title + removed.others(), Code: code, Range: r, Edits: edits})
		}
	}

	for _, b := range file.Bindings {
		if b.Unused() && static.ReportsUnused(b) && s.touches(b.NameRange) {
			try("Remove unused '"+b.Name+"'", static.CodeUnusedBinding, b.NameRange, func(r *removal) bool {
				r.binding(b)
				return true
			})
		}
	}
	for _, d := range attrset.Duplicates(tree) {
		if at := d.Name.Range(); s.touches(at) {
			try("Remove duplicate '"+strings.Join(d.Path, ".")+"'", static.CodeDuplicateBinding, at, func(r *removal) bool {
				return r.duplicate(d)
			})
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		if n.StartByte() > s.hi || n.EndByte() < s.lo {
			return false
		}
		switch n.Kind() {
		case "function_expression":
			s.unusedParameters(n, try)
		case "let_expression":
			if len(n.Entries()) > 0 {
				return true
			}
			keyword := s.tokens()[s.tokenAt(n.StartByte())]
			r := syntax.Range{Start: tree.PositionAt(keyword.Start), End: tree.PositionAt(keyword.End)}
			if s.touches(r) {
				try("Remove empty let", "", r, func(r *removal) bool { return r.dropLet(n, nil) })
			}
		case "inherit", "inherit_from":
			if len(n.ChildByFieldName("attrs").NamedChildren()) == 0 {
				try("Remove empty inherit", "", n.Range(), func(r *removal) bool {
					r.entry(n)
					return true
				})
			}
		}
		return true
	})
	return fixes
}

// AllUnused removes every binding of the file that is reported as unused, and
// the bindings only those use. One that a comment ignores stays.
func AllUnused(file *scopes.File, tree *syntax.Tree) (Fix, bool) {
	if file == nil || tree == nil || tree.Root().HasError() {
		return Fix{}, false
	}
	s := newSource(file, tree, syntax.Range{})
	r, ignored := s.newRemoval(), ignore.Parse(tree)
	for _, b := range file.Bindings {
		if b.Unused() && static.ReportsUnused(b) && !ignored.Silences(syntax.Diagnostic{Code: static.CodeUnusedBinding, Range: b.NameRange}) {
			r.binding(b)
		}
	}
	edits := r.edits()
	if !s.safe(edits) {
		return Fix{}, false
	}
	return Fix{Title: "Remove all unused bindings", Range: tree.Root().Range(), Edits: edits}, true
}

// removal collects what one fix removes, and follows what that used.
type removal struct {
	*source
	// refs holds the start of every reference, in the order of file.References,
	// and gone marks those that are removed.
	refs []int
	gone []bool
	// lost counts the removed references of each variable.
	lost map[*scopes.Variable]int
	// also names the bindings that go because nothing else uses them.
	also []string
	// queue holds the bindings still to remove.
	queue []*scopes.Binding
	// removed holds the entries and inherited names to remove, by offset. sets
	// holds the nodes they stand in, in the order they were met.
	removed map[int]bool
	sets    []syntax.Node
	seen    map[int]bool
	// done holds the finished edits.
	done []edit.Edit
}

func (s *source) newRemoval() *removal {
	r := &removal{source: s, lost: map[*scopes.Variable]int{}, removed: map[int]bool{}, seen: map[int]bool{}}
	r.gone = make([]bool, len(s.file.References))
	r.refs = make([]int, len(s.file.References))
	for i, ref := range s.file.References {
		r.refs[i] = s.tree.OffsetAt(ref.Range.Start)
	}
	return r
}

// others says which bindings go along.
func (r *removal) others() string {
	if len(r.also) == 0 {
		return ""
	}
	sort.Strings(r.also)
	return " and what only it uses: '" + strings.Join(r.also, "', '") + "'"
}

// binding removes b, and every let binding that is unused without it.
func (r *removal) binding(b *scopes.Binding) {
	r.queue = append(r.queue, b)
	r.follow()
}

func (r *removal) follow() {
	for len(r.queue) > 0 {
		b := r.queue[0]
		r.queue = r.queue[1:]
		entry := b.Entry()
		if entry.Kind() == "binding" {
			r.drop(entry.Parent(), entry)
			continue
		}
		r.name(entry, r.tree.OffsetAt(b.NameRange.Start), r.tree.OffsetAt(b.NameRange.End))
	}
}

// name removes the name at [start, end) from an inherit, or the whole inherit
// when no name is left.
func (r *removal) name(inherit syntax.Node, start, end int) {
	attrs := inherit.ChildByFieldName("attrs")
	r.removed[start] = true
	for _, attr := range attrs.NamedChildren() {
		if !r.removed[attr.StartByte()] {
			r.note(attrs)
			r.unref(start, end)
			return
		}
	}
	r.drop(inherit.Parent(), inherit)
}

// entry removes a whole set entry.
func (r *removal) entry(n syntax.Node) {
	r.drop(n.Parent(), n)
	r.follow()
}

func (r *removal) drop(set, entry syntax.Node) {
	r.note(set)
	r.removed[entry.StartByte()] = true
	r.unref(entry.StartByte(), entry.EndByte())
}

func (r *removal) note(set syntax.Node) {
	// A set and its first entry start at the same byte, but no two sets do.
	if !r.seen[set.StartByte()] {
		r.seen[set.StartByte()] = true
		r.sets = append(r.sets, set)
	}
}

// unref takes away the references in [start, end) and queues the let bindings
// that lose their last one.
func (r *removal) unref(start, end int) {
	for i := sort.SearchInts(r.refs, start); i < len(r.refs) && r.refs[i] < end; i++ {
		target := r.file.References[i].Target
		if r.gone[i] || target == nil || target.Var == nil {
			continue
		}
		r.gone[i] = true
		v := target.Var
		r.lost[v]++
		if r.lost[v] < len(v.Refs) || !static.ReportsUnused(target) {
			continue
		}
		if at := r.tree.OffsetAt(target.NameRange.Start); start <= at && at < end {
			continue // it goes with the text around it
		}
		r.queue = append(r.queue, target)
		r.also = append(r.also, target.Name)
	}
}

// duplicate removes the second copy of a name when both stand in the same set
// and spell the same value. A copy nobody uses is left alone: the other one would
// be reported next.
func (r *removal) duplicate(d attrset.Duplicate) bool {
	first, again := d.First.Entry, d.Entry
	if first.Kind() != again.Kind() || first.Parent().StartByte() != again.Parent().StartByte() ||
		first.ChildByFieldName("expression").Text() != again.ChildByFieldName("expression").Text() {
		return false
	}
	start := again.StartByte()
	if again.Kind() == "binding" {
		if d.First.Value.IsZero() || d.Value.IsZero() {
			return false // `a = 1; a.b = 1;`
		}
	} else {
		start = r.tree.OffsetAt(d.Name.Range().Start)
	}
	if b := r.bindingAt(start); b != nil && b.Var != nil && b.Unused() && b.DefScope.Kind == scopes.ScopeLet {
		return false
	}
	if again.Kind() == "binding" {
		r.drop(again.Parent(), again)
	} else {
		r.name(again, start, r.tree.OffsetAt(d.Name.Range().End))
	}
	// The first copy still uses all the second one did.
	r.queue, r.also = nil, nil
	return true
}

// edits returns what was removed as edits, in order.
func (r *removal) edits() []edit.Edit {
	for _, set := range r.sets {
		var items []syntax.Node
		all := true
		for _, item := range set.NamedChildren() {
			items = append(items, item)
			all = all && r.removed[item.StartByte()]
		}
		if parent := set.Parent(); all && parent.Kind() == "let_expression" && r.dropLet(parent, items) {
			continue
		}
		r.dropItems(items)
	}
	return sorted(r.done)
}

// dropItems adds the edits that take the removed items out of their list.
func (r *removal) dropItems(items []syntax.Node) {
	for i := 0; i < len(items); i++ {
		if !r.removed[items[i].StartByte()] {
			continue
		}
		first := i
		spans := []span{r.withComments(nodeSpan(items[i]))}
		for ; i+1 < len(items) && r.removed[items[i+1].StartByte()]; i++ {
			last, next := &spans[len(spans)-1], r.withComments(nodeSpan(items[i+1]))
			if strings.TrimSpace(string(r.text[last.end:next.start])) == "" {
				last.end = next.end
				*last = r.withCommentBehind(*last)
			} else {
				spans = append(spans, next)
			}
		}
		for j, sp := range spans {
			sp = r.withBlanks(sp, first == 0 && j == 0, i == len(items)-1 && j == len(spans)-1)
			r.done = append(r.done, edit.Edit{Start: sp.start, End: sp.end})
		}
	}
}

// dropLet replaces a let whose entries all go with its body. It reports false
// when a comment would be lost that belongs to none of them.
func (r *removal) dropLet(let syntax.Node, entries []syntax.Node) bool {
	body := let.ChildByFieldName("body")
	if body.IsZero() {
		return false
	}
	at := r.tokenAt(let.StartByte()) + 1
	in := r.nextCode(r.tokenAt(body.StartByte())-1, -1)
	for _, entry := range entries {
		sp := r.withComments(nodeSpan(entry))
		for ; at < in && r.tokens()[at].Start < sp.start; at++ {
			if r.isComment(at) {
				return false
			}
		}
		at = max(at, r.tokenAt(sp.end))
	}
	for ; at < in; at++ {
		if r.isComment(at) {
			return false
		}
	}
	r.done = append(r.done, edit.Edit{Start: let.StartByte(), End: r.tokens()[in+1].Start})
	return true
}

func nodeSpan(n syntax.Node) span { return span{n.StartByte(), n.EndByte()} }
