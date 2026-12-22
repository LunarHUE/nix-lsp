package main

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// shim is one option that a module renames, changes or removes.
type shim struct {
	kind string // rename, change or remove
	from string
	text string // the new path, or the advice for a removed option
}

// constructors maps the functions that make such modules to their arity.
var constructors = map[string]int{
	"mkRenamedOptionModule":          2,
	"mkRenamedOptionModuleWith":      1,
	"mkRemovedOptionModule":          2,
	"mkAliasOptionModule":            2,
	"mkAliasOptionModuleMD":          2,
	"mkMergedOptionModule":           3,
	"mkChangedOptionModule":          3,
	"mkSettingsRenamedOptionModules": 4, // Home Manager
	"mkSettingsChangedOptionModule":  1, // Home Manager
}

// readShims returns the shims a module file imports, and the calls it could not
// read as "line: text". oldest is the oldest release nixpkgs supported at the
// time: a rename newer than that does not warn yet, so it is left out.
func readShims(src []byte, oldest int) (shims []shim, skipped []string) {
	tree, err := syntax.Parse(src)
	if err != nil {
		return nil, nil
	}
	r := &reader{oldest: oldest, read: map[int]bool{}}
	r.module(r.eval(tree.Body(), nil))
	tree.Walk(func(n syntax.Node) bool {
		f := n.ChildByFieldName("function")
		if n.Kind() == "apply_expression" && constructors[lastName(f)] > 0 && !r.read[f.StartByte()] {
			skipped = append(skipped, strconv.Itoa(n.Range().Start.Line+1)+": "+strings.Join(strings.Fields(n.Text()), " "))
			return false
		}
		return true
	})
	return r.shims, skipped
}

func lastName(n syntax.Node) string {
	if n.Kind() == "select_expression" {
		n = n.ChildByFieldName("attrpath")
	}
	text := n.Text()
	return text[strings.LastIndexByte(text, '.')+1:]
}

// reader works out what the plain data in a module is: strings, lists, sets and
// the functions that build them. It runs nothing else. A value is one of the
// types below, or nil when it is unknown.
type reader struct {
	oldest int
	depth  int
	shims  []shim
	read   map[int]bool // offsets of the constructors behind shims
}

type (
	value    any
	function func(value) value
	set      map[string]func() value
	text     struct {
		s     string
		whole bool // false when part of it is unknown
	}
	list struct {
		items []value
		whole bool
	}
	library struct{} // lib, or a set inside it
	// call is a constructor applied to args, written at offset at.
	call struct {
		name string
		args []value
		at   int
	}
)

type env struct {
	outer *env
	names map[string]func() value
	with  value
}

func (e *env) find(name string) value {
	for s := e; s != nil; s = s.outer {
		if v, ok := s.names[name]; ok {
			return v()
		}
	}
	if name == "map" {
		return libraryValue(name)
	}
	for s := e; s != nil; s = s.outer {
		if v := attr(s.with, name); v != nil {
			return v
		}
	}
	return nil
}

// module records the shims that a module, or a function returning one, imports.
func (r *reader) module(v value) {
	for range 3 {
		f, ok := v.(function)
		if !ok {
			break
		}
		v = r.apply(f, nil)
	}
	switch v := v.(type) {
	case set:
		r.module(attr(v, "imports"))
	case list:
		for _, item := range v.items {
			r.module(item)
		}
	case call:
		r.record(v)
	}
}

func (r *reader) record(c call) {
	if len(c.args) < constructors[c.name] {
		return
	}
	add := func(kind string, from, to value) {
		a, ok := path(from)
		b, ok2 := path(to)
		if ok && ok2 {
			r.shims = append(r.shims, shim{kind, a, b})
			r.read[c.at] = true
		}
	}
	switch c.name {
	case "mkRenamedOptionModule":
		add("rename", c.args[0], c.args[1])
	case "mkRenamedOptionModuleWith":
		since, _ := attr(c.args[0], "sinceRelease").(int)
		switch {
		case since == 0:
		case since > r.oldest:
			r.read[c.at] = true
		default:
			add("rename", attr(c.args[0], "from"), attr(c.args[0], "to"))
		}
	case "mkAliasOptionModule", "mkAliasOptionModuleMD":
		r.read[c.at] = true
	case "mkRemovedOptionModule":
		if from, ok := path(c.args[0]); ok {
			advice, _ := c.args[1].(text)
			r.shims = append(r.shims, shim{"remove", from, strings.Join(strings.Fields(advice.s), " ")})
			r.read[c.at] = true
		}
	case "mkChangedOptionModule":
		add("change", c.args[0], c.args[1])
	case "mkMergedOptionModule":
		from, _ := c.args[0].(list)
		for _, item := range from.items {
			add("change", item, c.args[1])
		}
	case "mkSettingsChangedOptionModule":
		add("change", attr(c.args[0], "from"), join(attr(c.args[0], "to"), list{[]value{attr(c.args[0], "key")}, true}))
	case "mkSettingsRenamedOptionModules":
		options, ok := c.args[2].(set)
		specs, _ := c.args[3].(list)
		if !ok {
			return
		}
		transform := libraryValue("toSnakeCase")
		if options["transform"] != nil {
			transform = attr(options, "transform")
		}
		for _, spec := range specs.items {
			from, to := spec, spec
			if s, ok := spec.(set); ok {
				from, to = attr(s, "old"), attr(s, "new")
			} else {
				to = r.mapped(transform, toList(spec))
			}
			add("rename", join(c.args[0], toList(from)), join(c.args[1], toList(to)))
		}
	}
}

func (r *reader) apply(f, arg value) value {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > 200 {
		return nil
	}
	switch f := f.(type) {
	case function:
		return f(arg)
	case call:
		f.args = append(slices.Clone(f.args), arg)
		return f
	}
	return nil
}

func (r *reader) eval(n syntax.Node, e *env) value {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > 200 {
		return nil
	}
	switch n.Kind() {
	case "parenthesized_expression":
		return r.eval(n.ChildByFieldName("expression"), e)
	case "string_expression", "indented_string_expression":
		return r.text(n, e)
	case "integer_expression":
		i, _ := strconv.Atoi(n.Text())
		return i
	case "list_expression":
		out := list{whole: true}
		for _, item := range n.NamedChildren() {
			out.items = append(out.items, r.eval(item, e))
		}
		return out
	case "variable_expression":
		return located(e.find(n.Text()), n)
	case "select_expression":
		v := r.eval(n.ChildByFieldName("expression"), e)
		for _, name := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
			s, ok := name.Static()
			if !ok {
				return nil
			}
			v = attr(v, s)
		}
		return located(v, n)
	case "apply_expression":
		return r.apply(r.eval(n.ChildByFieldName("function"), e), r.eval(n.ChildByFieldName("argument"), e))
	case "binary_expression":
		left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		switch n.ChildByFieldName("operator").Text() {
		case "++":
			return join(r.eval(left, e), r.eval(right, e))
		case "+":
			a, ok := r.eval(left, e).(text)
			b, ok2 := r.eval(right, e).(text)
			return text{a.s + b.s, ok && ok2 && a.whole && b.whole}
		}
	case "function_expression":
		return function(func(arg value) value { return r.eval(n.ChildByFieldName("body"), bind(n, arg, e)) })
	case "with_expression":
		return r.eval(n.ChildByFieldName("body"), &env{outer: e, with: r.eval(n.ChildByFieldName("environment"), e)})
	case "let_expression":
		return r.eval(n.ChildByFieldName("body"), r.scope(n, e))
	case "rec_attrset_expression":
		return set(r.scope(n, e).names)
	case "attrset_expression":
		return set(r.entries(n, e, e))
	}
	return nil
}

// located notes where a constructor is written.
func located(v value, n syntax.Node) value {
	if c, ok := v.(call); ok && len(c.args) == 0 {
		c.at = n.StartByte()
		return c
	}
	return v
}

// bind returns the scope of a function's body. Only lib is known by its name.
func bind(fn syntax.Node, arg value, e *env) *env {
	names := map[string]func() value{}
	for _, child := range fn.NamedChildren() {
		switch child.Kind() {
		case "identifier":
			names[child.Text()] = func() value { return arg }
		case "formals":
			for _, formal := range child.NamedChildren() {
				name := formal.ChildByFieldName("name").Text()
				names[name] = func() value {
					if v := attr(arg, name); v != nil || name != "lib" {
						return v
					}
					return library{}
				}
			}
		}
	}
	delete(names, "")
	return &env{outer: e, names: names}
}

func (r *reader) scope(n syntax.Node, e *env) *env {
	s := &env{outer: e}
	s.names = r.entries(n, s, e)
	return s
}

// entries returns the attributes a set or let defines. Values see inner, and
// inherited names come from outer.
func (r *reader) entries(n syntax.Node, inner, outer *env) map[string]func() value {
	out := map[string]func() value{}
	put := func(name string, get func() value) {
		busy := false
		out[name] = func() value {
			if busy {
				return nil // defined by itself
			}
			busy = true
			defer func() { busy = false }()
			return get()
		}
	}
	for _, entry := range n.Entries() {
		if entry.Kind() == "binding" {
			// A nested path matters nowhere this looks, so only plain names count.
			if names, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath")); ok && len(names) == 1 {
				put(names[0], func() value { return r.eval(entry.ChildByFieldName("expression"), inner) })
			}
			continue
		}
		for _, name := range syntax.AttrPathOf(entry.ChildByFieldName("attrs")) {
			s, ok := name.Static()
			if !ok {
				continue
			}
			put(s, func() value {
				if entry.Kind() == "inherit" {
					return outer.find(s)
				}
				return attr(r.eval(entry.ChildByFieldName("expression"), inner), s)
			})
		}
	}
	return out
}

// text reads a string. The strings that matter are paths and prose, so the
// indentation of an indented string is left in.
func (r *reader) text(n syntax.Node, e *env) value {
	if s, ok := syntax.StaticName(n); ok {
		return text{s, true}
	}
	out := text{whole: true}
	for _, part := range n.NamedChildrenWithComments() {
		switch part.Kind() {
		case "string_fragment":
			out.s += part.Text()
		case "interpolation":
			v, ok := r.eval(part.ChildByFieldName("expression"), e).(text)
			if !ok {
				v.s = "..."
			}
			out.s += v.s
			out.whole = out.whole && v.whole
		case "escape_sequence":
			out.s += strings.TrimPrefix(strings.NewReplacer(`\n`, " ", `\t`, " ").Replace(part.Text()), `\`)
		}
	}
	return out
}

// attr returns v.name, or nil.
func attr(v value, name string) value {
	switch v := v.(type) {
	case set:
		if get := v[name]; get != nil {
			return get()
		}
	case library:
		return libraryValue(name)
	}
	return nil
}

// libraryValue returns what lib calls name. Only a few functions are known.
func libraryValue(name string) value {
	if constructors[name] > 0 {
		return call{name: name}
	}
	var r reader // for its depth limit only
	switch name {
	case "modules", "lists", "attrsets", "trivial", "strings", "hm", "deprecations":
		return library{}
	case "map", "concatMap":
		return function(func(f value) value { return function(func(xs value) value { return r.mapped(f, xs) }) })
	case "forEach":
		return function(func(xs value) value { return function(func(f value) value { return r.mapped(f, xs) }) })
	case "mapAttrsToList":
		return function(func(f value) value {
			return function(func(xs value) value {
				s, ok := xs.(set)
				out := list{whole: ok}
				for _, name := range sortedKeys(s) {
					out.items = append(out.items, r.apply(r.apply(f, text{name, true}), s[name]()))
				}
				return out
			})
		})
	case "toSnakeCase":
		return function(snakeCase)
	case "id":
		return function(func(x value) value { return x })
	case "flatten":
		return function(func(xs value) value { return xs }) // imports are flattened anyway
	}
	return nil
}

func (r *reader) mapped(f, xs value) value {
	in, _ := xs.(list)
	out := list{whole: in.whole}
	for _, x := range in.items {
		out.items = append(out.items, r.apply(f, x))
	}
	return out
}

func sortedKeys[V any](s map[string]V) []string {
	keys := make([]string, 0, len(s))
	for key := range s {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func toList(v value) value {
	if _, ok := v.(list); ok || v == nil {
		return v
	}
	return list{[]value{v}, true}
}

func join(a, b value) value {
	// Some constructors return a list of modules. It joins as one item.
	if c, ok := a.(call); ok {
		a = list{[]value{c}, true}
	}
	if c, ok := b.(call); ok {
		b = list{[]value{c}, true}
	}
	x, _ := a.(list)
	y, _ := b.(list)
	return list{slices.Concat(x.items, y.items), x.whole && y.whole}
}

// path returns an option path the way Nix prints it.
func path(v value) (string, bool) {
	l, _ := v.(list)
	if !l.whole || len(l.items) == 0 {
		return "", false
	}
	names := make([]string, len(l.items))
	for i, item := range l.items {
		s, ok := item.(text)
		if !ok || !s.whole {
			return "", false
		}
		names[i] = syntax.QuoteAttr(s.s)
	}
	return strings.Join(names, "."), true
}

// snakeCase is Home Manager's lib.hm.strings.toSnakeCase.
func snakeCase(v value) value {
	in, ok := v.(text)
	var b strings.Builder
	for _, c := range in.s {
		if unicode.IsUpper(c) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return text{b.String(), ok && in.whole}
}

// readOptions returns the option paths a module file seems to use, true for the
// ones it declares. It errs on the side of too many: the paths only show where another
// module system may have an option of its own.
func readOptions(src []byte) map[string]bool {
	tree, err := syntax.Parse(src)
	if err != nil {
		return nil
	}
	found := map[string]bool{}
	add := func(names []string, declared bool) {
		quoted := make([]string, len(names))
		for i, name := range names {
			quoted[i] = syntax.QuoteAttr(name)
		}
		if path := strings.Join(quoted, "."); path != "" {
			found[path] = found[path] || declared
		}
	}
	var declare func(n syntax.Node, prefix []string)
	declare = func(n syntax.Node, prefix []string) {
		n = syntax.Unwrap(n)
		if n.Kind() == "binary_expression" {
			declare(n.ChildByFieldName("left"), prefix)
			declare(n.ChildByFieldName("right"), prefix)
			return
		}
		entries := n.Entries()
		if len(entries) == 0 && len(prefix) > 0 {
			add(prefix, true)
		}
		for _, entry := range entries {
			names, ok := staticPrefix(entry.ChildByFieldName("attrpath"))
			full := slices.Concat(prefix, names)
			if ok {
				declare(entry.ChildByFieldName("expression"), full)
			} else {
				add(full, true)
			}
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "binding":
			names, ok := staticPrefix(n.ChildByFieldName("attrpath"))
			if len(names) == 0 || names[0] != "options" {
				return true
			}
			if ok {
				declare(n.ChildByFieldName("expression"), names[1:])
			} else {
				add(names[1:], true)
			}
		case "select_expression":
			if n.ChildByFieldName("expression").Text() == "config" {
				names, _ := staticPrefix(n.ChildByFieldName("attrpath"))
				add(names, false)
			}
		case "list_expression":
			var names []string
			for _, item := range n.NamedChildren() {
				s, ok := syntax.StaticName(item)
				if !ok || item.Kind() != "string_expression" {
					return true
				}
				names = append(names, s)
			}
			if len(names) > 1 {
				add(names, false)
			}
		}
		return true
	})
	return found
}

// staticPrefix returns the names of an attribute path up to the first computed
// one, and whether that was all of them.
func staticPrefix(attrpath syntax.Node) (names []string, all bool) {
	for _, name := range syntax.AttrPathOf(attrpath) {
		s, ok := name.Static()
		if !ok {
			return names, false
		}
		names = append(names, s)
	}
	return names, len(names) > 0
}
