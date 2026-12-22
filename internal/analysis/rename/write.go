package rename

import (
	"bytes"
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// write.go turns the marked names into edits. `inherit x;` cannot give x two
// names, so it becomes `x = n;`, and `inherit (s) x;` becomes `x = (s).n;`. The
// other way round, `x = n;` becomes `inherit x;` once n is called x. Both keep the
// text around the names, so that renaming back gives the same bytes.

type writer struct {
	*plan
	// converted holds the bindings that become an inherit, by the start of the
	// variable or of the selected attribute in their value.
	converted map[int]syntax.Node
	edits     []edit.Edit
	// marks holds the keys of tokens, inherited and converted, in order.
	marks []int
}

// final returns the name that token n has after the rename.
func (w *writer) final(n syntax.Node) string {
	if w.tokens[n.StartByte()] == n {
		return w.new
	}
	if n.Kind() == "variable_expression" {
		return n.Text()
	}
	name, _ := syntax.StaticName(n)
	return name
}

// source returns the name a binding of the form `x = n;` or `x = (s).n;` reads.
func (w *writer) source(binding syntax.Node) (name syntax.Node, ok bool) {
	value := binding.ChildByFieldName("expression")
	switch value.Kind() {
	case "variable_expression":
		return value, true
	case "select_expression":
		path := value.ChildByFieldName("attrpath").NamedChildren()
		base := value.ChildByFieldName("expression")
		if len(path) != 1 || !value.ChildByFieldName("default").IsZero() || base.Kind() != "parenthesized_expression" {
			return name, false
		}
		// `(f 1).x` needs its parentheses. Only a pair that does nothing marks what
		// was an inherit.
		inner := base.ChildByFieldName("expression")
		if inner.Kind() == "parenthesized_expression" {
			return path[0], base.EndByte()-base.StartByte() == inner.EndByte()-inner.StartByte()+2
		}
		return path[0], simple(inner)
	}
	return name, false
}

func simple(n syntax.Node) bool {
	switch n.Kind() {
	case "variable_expression", "attrset_expression", "rec_attrset_expression":
		return true
	case "select_expression":
		return n.ChildByFieldName("default").IsZero()
	}
	return false
}

func (w *writer) findConversions() {
	for _, token := range w.tokens {
		binding := token.Parent()
		for binding.Kind() == "attrpath" || binding.Kind() == "select_expression" {
			binding = binding.Parent()
		}
		if binding.Kind() != "binding" {
			continue
		}
		path := binding.ChildByFieldName("attrpath").NamedChildren()
		source, ok := w.source(binding)
		if !ok || len(path) != 1 || token != path[0] && token != source {
			continue
		}
		defined, static := syntax.StaticName(path[0])
		read, readStatic := syntax.StaticName(source)
		if source.Kind() == "variable_expression" {
			read, readStatic = source.Text(), true
		}
		if !static || !readStatic || defined == read || w.final(path[0]) != w.final(source) {
			continue
		}
		// A comment before the `=` has no place in an inherit.
		if before, _, _ := bytes.Cut(w.src[path[0].EndByte():binding.ChildByFieldName("expression").StartByte()], []byte("=")); len(bytes.TrimSpace(before)) == 0 {
			w.converted[source.StartByte()] = binding
		}
	}
}

func (w *writer) replace(start, end int, text ...string) {
	w.edits = append(w.edits, edit.Edit{Start: start, End: end, Text: strings.Join(text, "")})
}

func (w *writer) text(start, end int) string { return string(w.src[start:end]) }

func (w *writer) write() ([]edit.Edit, error) {
	w.marks = slices.AppendSeq(slices.Collect(maps.Keys(w.tokens)), maps.Keys(w.inherited))
	w.marks = slices.AppendSeq(w.marks, maps.Keys(w.converted))
	slices.Sort(w.marks)
	w.marks = slices.Compact(w.marks)
	for _, at := range slices.Sorted(maps.Keys(w.inherited)) {
		if err := w.writeInherited(w.inherited[at]); err != nil {
			return nil, err
		}
	}
	for _, at := range slices.Sorted(maps.Keys(w.converted)) {
		if err := w.writeConverted(w.converted[at]); err != nil {
			return nil, err
		}
	}
	byStart := func(a, b edit.Edit) int { return cmp.Compare(a.Start, b.Start) }
	slices.SortStableFunc(w.edits, byStart)
	larger := w.edits
	for _, at := range slices.Sorted(maps.Keys(w.tokens)) {
		for len(larger) > 0 && larger[0].End <= at {
			larger = larger[1:]
		}
		if len(larger) > 0 && larger[0].Start <= at {
			continue // written as part of an inherit
		}
		e, err := w.spell(w.tokens[at], w.new)
		if err != nil {
			return nil, err
		}
		w.edits = append(w.edits, e)
	}
	slices.SortStableFunc(w.edits, byStart)
	return w.edits, nil
}

// skip returns the offset of the next token at or after at.
func (w *writer) skip(at int) int {
	for at < len(w.src) {
		switch {
		case bytes.HasPrefix(w.src[at:], []byte("/*")):
			end := bytes.Index(w.src[at+2:], []byte("*/"))
			if end < 0 {
				return len(w.src)
			}
			at += 2 + end + 2
		case w.src[at] == '#':
			for at < len(w.src) && w.src[at] != '\n' && w.src[at] != '\r' {
				at++
			}
		case strings.IndexByte(" \t\r\n", w.src[at]) >= 0:
			at++
		default:
			return at
		}
	}
	return at
}

// parens returns the span of `(e)` in `inherit (e) x;`, or ok=false for a plain
// inherit.
func (w *writer) parens(entry syntax.Node) (open, end int, ok bool) {
	if entry.Kind() != "inherit_from" {
		return 0, 0, false
	}
	return w.skip(entry.StartByte() + len("inherit")), w.skip(entry.ChildByFieldName("expression").EndByte()) + 1, true
}

// plainGap returns gap, or instead when it has a comment, which must not be
// written twice.
func plainGap(gap, instead string) string {
	if hasComment([]byte(gap)) {
		return instead
	}
	return gap
}

// writeInherited changes a name in an inherit, or takes it out as a binding.
func (w *writer) writeInherited(name *inheritedName) error {
	attr := name.attr
	defined, read := w.old, w.old
	if name.defines {
		defined = w.new
	}
	if name.reads {
		read = w.new
	}
	if defined == read {
		e, err := w.spell(attr, defined)
		w.edits = append(w.edits, e)
		return err
	}
	definedText, err := w.spelled(attr, defined)
	if err != nil {
		return err
	}
	entry := attr.Parent().Parent()
	open, end, from := w.parens(entry)
	var binding, header string // header is everything before the first name
	source := read
	if from {
		if source, err = w.spelled(attr, read); err != nil {
			return err
		}
		source = "." + source
	} else if !syntax.IsPlainAttr(read) {
		if read == w.new {
			return notValid(read)
		}
		return refuse("%q needs quotes, so the inherit on line %d cannot be written with two names.", read, w.line(attr))
	}

	attrs := attr.Parent().NamedChildren()
	k, last := slices.Index(attrs, attr), len(attrs)-1
	start := entry.StartByte()
	first := attrs[0].StartByte()
	wrap := from && !simple(entry.ChildByFieldName("expression"))
	if last == 0 {
		if !from {
			w.replace(start, attr.EndByte(), definedText, " =", w.text(start+len("inherit"), first), source)
			return nil
		}
		before, after := "", ""
		if wrap {
			before, after = "(", ")"
		}
		gap := w.text(end, first)
		if gap == " " {
			gap = ""
		}
		w.replace(start, open, definedText, " =", w.text(start+len("inherit"), open), before)
		w.replace(end, attr.EndByte(), after, gap, source)
		return nil
	}

	header = "inherit" + plainGap(w.text(start+len("inherit"), first), " ")
	binding = definedText + " = " + source + ";"
	if from {
		base, err := w.copied(open, end)
		if err != nil {
			return err
		}
		header = "inherit" + plainGap(w.text(start+len("inherit"), open), " ") + base + plainGap(w.text(end, first), " ")
		if wrap {
			base = "(" + base + ")"
		}
		binding = definedText + " = " + base + source + ";"
	}
	switch k {
	case 0:
		w.replace(start, start, binding, w.text(attr.EndByte(), attrs[1].StartByte()))
		w.replace(attr.StartByte(), attrs[1].StartByte())
	case last:
		w.replace(attrs[k-1].EndByte(), attr.EndByte())
		w.replace(entry.EndByte(), entry.EndByte(), w.text(attrs[k-1].EndByte(), attr.StartByte()), binding)
	default:
		w.replace(attrs[k-1].EndByte(), attrs[k+1].StartByte(),
			plainGap(w.text(attrs[last].EndByte(), entry.EndByte()-1), ""), ";",
			w.text(attrs[k-1].EndByte(), attr.StartByte()), binding,
			w.text(attr.EndByte(), attrs[k+1].StartByte()), header)
	}
	return nil
}

// copied returns the text of a span to write a second time, with its names
// changed.
func (w *writer) copied(start, end int) (string, error) {
	var edits []edit.Edit
	for _, at := range w.marked(start, end) {
		token, ok := w.tokens[at]
		if _, converted := w.converted[at]; !ok || converted || defines(token) {
			// Two copies would hold two variables, which could not be renamed as one.
			return "", refuse("The inherit on line %d would need a second copy of the code that defines the name.", w.tree.PositionAt(start).Line+1)
		}
		e, err := w.spell(token, w.new)
		if err != nil {
			return "", err
		}
		e.Start -= start
		e.End -= start
		edits = append(edits, e)
	}
	out, _ := edit.Apply(w.src[start:end], edits)
	return string(out), nil
}

// defines reports whether a variable name is a definition and not a use.
func defines(name syntax.Node) bool {
	parent := name.Parent()
	return parent.Kind() == "attrpath" && parent.Parent().Kind() == "binding" ||
		name.Kind() == "identifier" && parent.Kind() != "attrpath"
}

// marked returns the marks in a span.
func (w *writer) marked(start, end int) []int {
	from, _ := slices.BinarySearch(w.marks, start)
	to, _ := slices.BinarySearch(w.marks, end)
	return w.marks[from:to]
}

// writeConverted turns `x = n;` into `inherit x;`, and joins it to the inherits
// it was split from.
func (w *writer) writeConverted(binding syntax.Node) error {
	name := binding.ChildByFieldName("attrpath").NamedChildren()[0]
	value := binding.ChildByFieldName("expression")
	source, _ := w.source(binding)
	start, end := binding.StartByte(), binding.EndByte()
	text, err := w.spelled(name, w.final(name))
	if err != nil {
		return err
	}
	open, close, from := 0, 0, value.Kind() == "select_expression"
	if from {
		if text, err = w.spelled(source, w.final(source)); err != nil {
			return err
		}
		base := value.ChildByFieldName("expression")
		if inner := base.ChildByFieldName("expression"); inner.Kind() == "parenthesized_expression" {
			base = inner
		}
		open, close = base.StartByte(), base.EndByte()
	}

	entries := binding.Parent().NamedChildren()
	i := slices.Index(entries, binding)
	base := binding
	// joins reports whether entry was one inherit with the binding: same source,
	// and on the same line or indented as part of the first one.
	joins := func(entry, first, second syntax.Node) bool {
		attrs := entry.ChildByFieldName("attrs").NamedChildren()
		entryOpen, entryEnd, entryFrom := w.parens(entry)
		if len(attrs) == 0 || entryFrom != from || !from && entry.Kind() != "inherit" ||
			from && w.text(entryOpen, entryEnd) != w.text(open, close) ||
			len(w.marked(attrs[0].StartByte(), entry.EndByte())) > 0 {
			return false
		}
		if from {
			// Only one of the two copies of the source stays.
			if _, err := w.copied(open, close); err != nil {
				return false
			}
		}
		gap := w.text(first.EndByte(), second.StartByte())
		return !strings.ContainsAny(gap, "\r\n") || w.column(second) > w.column(base)
	}
	var before, after syntax.Node
	if i > 0 {
		base = entries[i-1]
		if joins(base, base, binding) {
			before = base
		} else {
			base = binding
		}
	}
	if i+1 < len(entries) && joins(entries[i+1], binding, entries[i+1]) {
		after = entries[i+1]
	}

	var lastBefore, firstAfter int
	if !before.IsZero() {
		lastBefore = before.ChildByFieldName("attrs").EndByte()
		text = w.text(before.EndByte(), start) + text
	}
	if !after.IsZero() {
		firstAfter = after.ChildByFieldName("attrs").StartByte()
		text += w.text(end, after.StartByte())
	}
	switch {
	case !before.IsZero() && !after.IsZero():
		w.replace(lastBefore, firstAfter, text)
	case !before.IsZero():
		w.replace(lastBefore, end, text, w.text(lastBefore, before.EndByte()))
	case !after.IsZero():
		header, err := w.copied(after.StartByte(), firstAfter)
		if err != nil {
			return err
		}
		w.replace(start, firstAfter, header, text)
	default:
		equals := w.skip(name.EndByte()) + 1
		if !from {
			w.replace(start, value.EndByte(), "inherit", w.text(equals, value.StartByte()), text)
			break
		}
		outer := value.ChildByFieldName("expression")
		gap := w.text(outer.EndByte(), w.skip(outer.EndByte()))
		if gap == "" {
			gap = " "
		}
		w.replace(start, open, "inherit", w.text(equals, outer.StartByte()))
		w.replace(close, value.EndByte(), gap, text)
	}
	return nil
}

// column returns the number of bytes before n on its line.
func (w *writer) column(n syntax.Node) int {
	return n.StartByte() - 1 - bytes.LastIndexAny(w.src[:n.StartByte()], "\r\n")
}
