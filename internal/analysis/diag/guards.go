package diag

import (
	"maps"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Guards records where a file's own code has established that an attribute or a
// file exists: `pkgs ? x`, `hasAttr`, `pathExists`, and `a.b or default`. It is
// immutable once built, so one value per tree can be shared. Nil means the file
// has no guards.
//
// Names are matched by spelling, not scope, and every doubt counts as guarded.
// That can hide a real problem but never adds a false one.
type Guards struct {
	tests map[string][]test // by the base of what
	lets  []let             // by start
	refs  map[string][]int  // name -> offsets that use it
	names map[string]*name
}

// test is one existence check and the code that runs only when it succeeded.
type test struct {
	what  subject
	where *region
}

// let is the span of a let or rec binding's value, which runs only where the
// name is used. outer is the index of the let around it, or -1.
type let struct {
	name              string
	start, end, outer int
}

// region is a span of source plus every region in more. Regions form a graph so
// that a test stored in a variable can cover all uses of that variable without
// copying. The graph may have cycles.
type region struct {
	start, end int
	more       []*region
}

type name struct {
	whenTrue, whenFalse region
	bound               int         // how many times the file binds this name
	alias               syntax.Node // the bound value
	attr                string      // set when bound by `inherit (alias) attr`
}

// subject names the thing a test or a finding is about: `pkgs.a.b` is base
// "pkgs" with segs a and b, `./x/y` is base "path" with segs x and y. An empty
// base is unknown, and open means more segments may follow.
type subject struct {
	base string
	segs []string
	open bool
}

const pathBase = "path"

// conditional names the library functions whose first argument is a condition
// for the rest. Any other function might use a test either way round.
var conditional = map[string]bool{
	"optional": true, "optionals": true, "optionalString": true, "optionalAttrs": true, "mkIf": true,
}

// GuardsOf collects the guards of a tree in one pass.
func GuardsOf(tree *syntax.Tree) *Guards {
	if tree == nil || tree.Root().HasError() {
		return nil
	}
	g := &Guards{tests: make(map[string][]test), refs: make(map[string][]int), names: make(map[string]*name)}
	var pending []pendingTest
	w := walker{g: g, pending: &pending, outer: -1}
	w.walk(tree.Root(), nil, nil)
	if len(pending) == 0 {
		return nil
	}
	// Aliases resolve only once every binding has been seen.
	for _, p := range pending {
		what := p.resolve(g)
		if p.file && what.base != pathBase {
			what = anyFile(g)
		}
		g.tests[what.base] = append(g.tests[what.base], test{what, p.where})
	}
	// Keep only what covers reads: a Guards lives as long as its tree.
	bound := make(map[string]bool, len(g.lets))
	for _, l := range g.lets {
		bound[l.name] = true
	}
	maps.DeleteFunc(g.refs, func(s string, _ []int) bool { return !bound[s] })
	maps.DeleteFunc(g.names, func(_ string, n *name) bool { return n.alias.IsZero() })
	return g
}

type pendingTest struct {
	file    bool
	resolve func(*Guards) subject
	where   *region
}

type walker struct {
	g       *Guards
	pending *[]pendingTest
	outer   int // index of the innermost let, or -1
}

func (w walker) test(file bool, where *region, resolve func(*Guards) subject) {
	if where != nil {
		*w.pending = append(*w.pending, pendingTest{file, resolve, where})
	}
}

// let records the binding of a name to value and returns the walker for value.
func (w walker) let(name string, value syntax.Node) walker {
	w.g.lets = append(w.g.lets, let{name, value.StartByte(), value.EndByte(), w.outer})
	w.outer = len(w.g.lets) - 1
	return w
}

func (w walker) name(s string) *name {
	n := w.g.names[s]
	if n == nil {
		n = &name{}
		w.g.names[s] = n
	}
	return n
}

// walk visits n. yes and no are the regions that run only when n evaluated to
// true and to false; both are nil where n is not used as a condition.
func (w walker) walk(n syntax.Node, yes, no *region) {
	field := n.ChildByFieldName
	switch n.Kind() {
	case "if_expression":
		then, other := field("consequence"), field("alternative")
		w.walk(field("condition"), span(then, then), span(other, other))
		w.walk(then, yes, no)
		w.walk(other, yes, no)
	case "assert_expression":
		body := field("body")
		w.walk(field("condition"), span(body, body), nil)
		w.walk(body, yes, no)
	case "with_expression":
		w.walk(field("environment"), nil, nil)
		w.walk(field("body"), yes, no)
	case "parenthesized_expression":
		w.walk(field("expression"), yes, no)
	case "let_expression":
		w.bindings(n, true)
		w.walk(field("body"), yes, no)
	case "rec_attrset_expression", "let_attrset_expression":
		w.bindings(n, true)
	case "attrset_expression":
		w.bindings(n, false)
	case "function_expression":
		w.name(field("universal").Text()).bound++
		for _, formal := range field("formals").NamedChildren() {
			w.name(formal.ChildByFieldName("name").Text()).bound++
			w.walk(formal.ChildByFieldName("default"), nil, nil)
		}
		w.walk(field("body"), yes, no)
	case "unary_expression":
		if field("operator").Text() == "!" {
			yes, no = no, yes
		}
		w.walk(field("argument"), yes, no)
	case "binary_expression":
		left, right := field("left"), field("right")
		switch field("operator").Text() {
		case "&&":
			w.walk(left, span(right, right, yes), no)
			w.walk(right, yes, no)
		case "||":
			w.walk(left, yes, span(right, right, no))
			w.walk(right, yes, no)
		case "->":
			w.walk(left, span(right, right, no), yes)
			w.walk(right, yes, no)
		default:
			w.children(n, yes, no)
		}
	case "has_attr_expression":
		w.test(false, yes, func(g *Guards) subject {
			return g.resolve(field("expression"), 0).with(field("attrpath").NamedChildren())
		})
		w.children(n, nil, nil)
	case "select_expression":
		if fallback := field("default"); !fallback.IsZero() {
			where := &region{start: n.StartByte(), end: fallback.StartByte()}
			w.test(false, where, func(g *Guards) subject { return g.resolve(n, 0) })
		} else if calledName(n) == "pathExists" {
			w.test(true, either(yes, no), anyFile)
		}
		w.children(n, nil, nil)
	case "variable_expression":
		s := n.Text()
		if s == "pathExists" {
			w.test(true, either(yes, no), anyFile)
		}
		w.g.refs[s] = append(w.g.refs[s], n.StartByte())
		v := w.name(s)
		if yes != nil {
			v.whenTrue.more = append(v.whenTrue.more, yes)
		}
		if no != nil {
			v.whenFalse.more = append(v.whenFalse.more, no)
		}
	case "apply_expression":
		w.apply(n, yes, no)
	default:
		w.children(n, yes, no)
	}
}

// children visits n's children where it is unknown how n uses their value.
func (w walker) children(n syntax.Node, yes, no *region) {
	both := either(yes, no)
	for _, child := range n.NamedChildren() {
		w.walk(child, both, both)
	}
}

func (w walker) apply(n syntax.Node, yes, no *region) {
	var args []syntax.Node
	fn := n
	for fn.Kind() == "apply_expression" {
		args = append(args, fn.ChildByFieldName("argument"))
		fn = fn.ChildByFieldName("function")
	}
	slices.Reverse(args)

	called := calledName(fn)
	switch {
	case called == "pathExists":
		w.test(true, yes, func(g *Guards) subject { return g.resolve(args[0], 0) })
	case strings.HasPrefix(called, "hasAttr") && len(args) > 1:
		w.test(false, yes, func(g *Guards) subject {
			segs := []syntax.Node{syntax.Unwrap(args[0])}
			if segs[0].Kind() == "list_expression" {
				segs = segs[0].NamedChildren()
			}
			return g.resolve(args[1], 0).with(segs)
		})
	default:
		w.walk(fn, nil, nil)
	}
	last := args[len(args)-1]
	for i, arg := range args {
		var rest *region
		if i+1 < len(args) {
			rest = span(args[i+1], last)
		}
		if i == 0 && conditional[called] {
			w.walk(arg, rest, nil)
			continue
		}
		both := either(either(yes, no), rest)
		w.walk(arg, both, both)
	}
}

// bindings visits a set of bindings. scoped sets bring their names into scope.
func (w walker) bindings(n syntax.Node, scoped bool) {
	for _, entry := range n.Entries() {
		attrs := entry.ChildByFieldName("attrs").NamedChildren()
		value := entry.ChildByFieldName("expression")
		switch entry.Kind() {
		case "binding":
			segs := entry.ChildByFieldName("attrpath").NamedChildren()
			for _, seg := range segs {
				w.walk(seg, nil, nil)
			}
			key, ok := "", false
			if scoped && len(segs) > 0 {
				key, ok = syntax.StaticName(segs[0])
			}
			if !ok {
				w.walk(value, nil, nil)
				continue
			}
			v, inner := w.name(key), w.let(key, value)
			v.bound++
			if len(segs) == 1 {
				v.alias = value
				inner.walk(value, &v.whenTrue, &v.whenFalse)
				continue
			}
			v.bound++ // `a.b = ...` says little about `a`
			inner.walk(value, nil, nil)
		case "inherit_from":
			w.walk(value, nil, nil)
			for _, attr := range attrs {
				if key, ok := syntax.StaticName(attr); ok && scoped {
					v := w.name(key)
					v.bound++
					v.alias, v.attr = value, key
					w.let(key, attr)
				}
			}
		case "inherit":
			for _, attr := range attrs {
				if key, ok := syntax.StaticName(attr); ok {
					w.g.refs[key] = append(w.g.refs[key], attr.StartByte())
					if scoped {
						w.name(key).bound++
					}
				}
			}
		}
	}
}

// resolve names what an expression refers to, following variables that are bound
// once to something nameable. depth stops cycles.
func (g *Guards) resolve(n syntax.Node, depth int) subject {
	n = syntax.Unwrap(n)
	field := n.ChildByFieldName
	switch n.Kind() {
	case "variable_expression":
		s := n.Text()
		if v := g.names[s]; v != nil && v.bound == 1 && !v.alias.IsZero() && depth < 32 {
			target := g.resolve(v.alias, depth+1)
			if v.attr != "" && target.base != "" {
				target.segs = append(slices.Clip(target.segs), v.attr)
			}
			if target.base != "" {
				return target
			}
		}
		if s == "config" {
			s = "options" // the two sets have the same shape
		}
		return subject{base: s}
	case "select_expression":
		return g.resolve(field("expression"), depth).with(field("attrpath").NamedChildren())
	case "path_expression":
		if slices.ContainsFunc(n.NamedChildren(), func(c syntax.Node) bool { return c.Kind() == "interpolation" }) {
			return anyFile(g)
		}
		return pathSubject(n.Text())
	case "spath_expression", "hpath_expression":
		return subject{base: pathBase, segs: []string{n.Text()}}
	case "binary_expression":
		left := g.resolve(field("left"), depth)
		if field("operator").Text() != "+" || left.base != pathBase {
			return subject{}
		}
		text, ok := syntax.StaticName(syntax.Unwrap(field("right")))
		if !ok || left.open {
			return anyFile(g)
		}
		return pathSubject(strings.Join(left.segs, "/") + text)
	}
	return subject{}
}

func pathSubject(text string) subject {
	return subject{base: pathBase, segs: strings.Split(path.Clean(text), "/")}
}

// with appends attribute names, stopping at the first computed one.
func (s subject) with(segs []syntax.Node) subject {
	s.segs = slices.Clip(s.segs)
	for _, seg := range segs {
		text, ok := syntax.StaticName(seg)
		if !ok || s.open {
			s.open = true
			return s
		}
		s.segs = append(s.segs, text)
	}
	return s
}

// proves reports whether the test succeeding means s exists, or might mean it.
func (t test) proves(s subject) bool {
	what := t.what
	if what.base == "" {
		return len(what.segs) == 0 || s.open || slices.Contains(s.segs, what.segs[0])
	}
	if what.base != s.base {
		return false
	}
	shared := min(len(what.segs), len(s.segs))
	return slices.Equal(what.segs[:shared], s.segs[:shared]) && (len(s.segs) == shared || what.open)
}

// covers reports whether the thing at r is known, or may be known, to exist.
func (g *Guards) covers(tree *syntax.Tree, r syntax.Range) bool {
	if g == nil {
		return false
	}
	start, end := tree.OffsetAt(r.Start), tree.OffsetAt(r.End)
	s := g.subjectAt(tree.Root(), start, end)
	if s.base == "" && len(s.segs) == 0 {
		return false
	}
	covering := func(t test) bool {
		return t.proves(s) && g.reached(start, t.where, make(map[*region]bool), make(map[string]bool))
	}
	return slices.ContainsFunc(g.tests[s.base], covering) || slices.ContainsFunc(g.tests[""], covering)
}

// reached reports whether pos lies in where, directly or because pos sits in a
// binding that some code in where uses.
func (g *Guards) reached(pos int, where *region, seenRegions map[*region]bool, seenNames map[string]bool) bool {
	clear(seenRegions)
	if where.contains(pos, seenRegions) {
		return true
	}
	last := sort.Search(len(g.lets), func(i int) bool { return g.lets[i].start > pos }) - 1
	for i := last; i >= 0; i = g.lets[i].outer {
		l := g.lets[i]
		if pos >= l.end || seenNames[l.name] {
			continue
		}
		seenNames[l.name] = true
		for _, ref := range g.refs[l.name] {
			if g.reached(ref, where, seenRegions, seenNames) {
				return true
			}
		}
	}
	return false
}

func (r *region) contains(pos int, seen map[*region]bool) bool {
	if r == nil || seen[r] {
		return false
	}
	seen[r] = true
	if r.start <= pos && pos < r.end {
		return true
	}
	return slices.ContainsFunc(r.more, func(m *region) bool { return m.contains(pos, seen) })
}

// subjectAt names what the source between start and end refers to.
func (g *Guards) subjectAt(root syntax.Node, start, end int) subject {
	chain := []syntax.Node{root}
	for {
		children := chain[len(chain)-1].ChildrenTouching(start)
		i := slices.IndexFunc(children, func(c syntax.Node) bool {
			return c.StartByte() <= start && end <= c.EndByte()
		})
		if i < 0 {
			break
		}
		chain = append(chain, children[i])
	}
	for i := len(chain) - 1; i > 0; i-- {
		n, parent := chain[i], chain[i-1]
		switch n.Kind() {
		case "identifier", "string_expression", "string_fragment", "path_fragment":
			continue
		case "attrpath", "inherited_attrs":
			base := parent.ChildByFieldName("expression")
			var segs []syntax.Node
			for _, seg := range n.NamedChildren() {
				if seg.EndByte() <= end && (n.Kind() == "attrpath" || seg.StartByte() >= start) {
					segs = append(segs, seg)
				}
			}
			switch parent.Kind() {
			case "select_expression", "inherit_from":
				return g.resolve(base, 0).with(segs)
			case "binding":
				// An option being set. Its full path spans the enclosing sets, so
				// any test on the options tree may be about it.
				return subject{base: "options", open: true}
			}
			return subject{}
		}
		return g.resolve(n, 0)
	}
	return subject{}
}

func anyFile(*Guards) subject { return subject{base: pathBase, open: true} }

func span(from, to syntax.Node, more ...*region) *region {
	r := &region{start: from.StartByte(), end: to.EndByte()}
	for _, m := range more {
		if m != nil {
			r.more = append(r.more, m)
		}
	}
	return r
}

func either(a, b *region) *region {
	switch {
	case a == nil || a == b:
		return b
	case b == nil:
		return a
	}
	return &region{more: []*region{a, b}}
}

// calledName is the last name of a function: "optional" for `lib.optional`.
func calledName(fn syntax.Node) string {
	fn = syntax.Unwrap(fn)
	switch fn.Kind() {
	case "variable_expression":
		return fn.Text()
	case "select_expression":
		segs := fn.ChildByFieldName("attrpath").NamedChildren()
		if len(segs) > 0 {
			s, _ := syntax.StaticName(segs[len(segs)-1])
			return s
		}
	}
	return ""
}
