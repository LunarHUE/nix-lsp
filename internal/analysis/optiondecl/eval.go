package optiondecl

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// eval.go evaluates the part of Nix that names and builds options. A value that the
// source does not give is unknown, and everything that depends on it is too.

const (
	// evalFuel bounds the expressions that one file may evaluate, and evalDepth how
	// deep they may nest.
	evalFuel  = 200_000
	evalDepth = 300
)

// value is one of the types below, or nil if it is unknown.
type value any

type (
	// text is a string. It is not exact if some of it is unknown, in which case s
	// has the source of that part.
	text struct {
		s     string
		exact bool
	}
	// constant is a number, a boolean or null, as written.
	constant string
	// filePath is a path literal, resolved against the file that has it.
	filePath string
	// markup is what literalExpression and literalMD return.
	markup struct {
		text     text
		markdown bool
	}
	list struct {
		items []*thunk
		open  bool // there may be more
	}
	set struct {
		attrs map[string]*thunk
		// open says that there may be more attributes than the known ones.
		open bool
		// rest has the attributes that attrs lacks, or is nil.
		rest value
		// option says that this is what mkOption returns.
		option bool
	}
	function struct {
		node syntax.Node
		env  *env
	}
	// native is a function of Nix or nixpkgs with the arguments it has so far.
	native struct {
		name string
		args []*thunk
	}
	// outside is a value that comes from outside the file, such as a module
	// argument, with the names selected from it. If lib is set, path starts at
	// nixpkgs' lib.
	outside struct {
		path []string
		lib  bool
	}
)

// thunk is an expression that is evaluated when something asks for it.
type thunk struct {
	node syntax.Node
	env  *env
	// from is the set that node, an inherited name, comes from.
	from *thunk
	// merged holds sets that together are the value.
	merged []*thunk
	// unsure says that the attribute may be missing or have another value.
	unsure bool

	value value
	state evalState
}

type evalState int

const (
	waiting evalState = iota
	running
	done
)

func known(v value) *thunk { return &thunk{value: v, state: done} }

// env is a scope: names, or the set of a `with`.
type env struct {
	up    *env
	names map[string]*thunk
	with  *thunk
	src   *Source
	// called says that names are the parameters of a function that got its arguments
	// from the source. Their names mean nothing to a reader of the call.
	called bool
}

type evaluator struct {
	work    Workspace
	fuel    int
	depth   int
	envs    map[syntax.Node]*env
	helpers map[string]value
	result  Result
	// open holds the modules of the submodules that emit is inside of.
	open []*thunk
	// unreadTop is set if the first names of the module's options are not all known.
	unreadTop bool
	// files has the paths of the files whose whole value is a set.
	files map[*set]string
	// placing is set while emit looks for what is at a path of the options.
	placing bool
	// inside has the sets that emit is inside of and the types that describe is, as
	// both can contain themselves.
	inside map[any]bool
}

// enter reports whether there is fuel to look inside of v, a pointer, and v is not in
// itself. The caller calls leave when it is done with v.
func (e *evaluator) enter(v any) (leave func(), ok bool) {
	if e.fuel <= 0 || e.inside[v] {
		return nil, false
	}
	e.fuel--
	e.inside[v] = true
	return func() { delete(e.inside, v) }, true
}

func (e *evaluator) force(t *thunk) value {
	if t == nil || t.state == running {
		return nil
	}
	if t.state == done {
		return t.value
	}
	t.state = running
	switch {
	case t.merged != nil:
		t.value = e.mergeAll(t.merged)
	case t.from != nil:
		t.value = e.selectName(e.force(t.from), t.node.Text())
		if name, ok := syntax.StaticName(t.node); ok && name != t.node.Text() {
			t.value = e.selectName(e.force(t.from), name)
		}
	default:
		t.value = e.eval(t.node, t.env)
	}
	t.state = done
	return t.value
}

func (e *evaluator) eval(node syntax.Node, env *env) value {
	if e.fuel <= 0 || e.depth >= evalDepth || node.IsZero() {
		return nil
	}
	e.fuel--
	e.depth++
	defer func() { e.depth-- }()
	if f, argument, ok := syntax.Application(node); ok {
		return e.apply(e.eval(f, env), &thunk{node: argument, env: env})
	}
	field := node.ChildByFieldName
	switch node.Kind() {
	case "parenthesized_expression":
		return e.eval(field("expression"), env)
	case "let_expression", "with_expression", "assert_expression":
		return e.eval(field("body"), e.bodyEnv(node, env))
	case "let_attrset_expression":
		return e.selectName(&set{attrs: e.bodyEnv(node, env).names}, "body")
	case "rec_attrset_expression":
		return &set{attrs: e.bodyEnv(node, env).names}
	case "attrset_expression":
		return e.attrset(node, env, env, map[string]*thunk{})
	case "function_expression":
		return function{node, env}
	case "list_expression":
		var items []*thunk
		for _, item := range node.NamedChildren() {
			items = append(items, &thunk{node: item, env: env})
		}
		return list{items: items}
	case "string_expression", "indented_string_expression":
		return e.stringText(node, env)
	case "integer_expression", "float_expression":
		return constant(node.Text())
	case "path_expression":
		if name := node.Text(); !strings.Contains(name, "${") {
			return filePath(filepath.Join(filepath.Dir(env.src.Path), filepath.FromSlash(name)))
		}
	case "variable_expression", "identifier":
		return e.name(node.Text(), env)
	case "select_expression":
		return e.selection(node, env)
	case "has_attr_expression":
		return e.hasAttr(node, env)
	case "if_expression":
		return e.condition(node, env)
	case "unary_expression":
		if v := e.eval(field("argument"), env); field("operator").Text() == "!" {
			return not(v)
		}
	case "binary_expression":
		return e.operation(field("operator").Text(), &thunk{node: field("left"), env: env}, &thunk{node: field("right"), env: env})
	}
	return nil
}

// bodyEnv returns the scope that node, a let, with, or rec set, has inside. Asking
// again gives the same one, so that a value is evaluated once.
func (e *evaluator) bodyEnv(node syntax.Node, up *env) *env {
	switch node.Kind() {
	case "with_expression":
		return &env{up: up, src: up.src, with: &thunk{node: node.ChildByFieldName("environment"), env: up}}
	case "assert_expression":
		return up
	}
	inner := &env{up: up, src: up.src, names: map[string]*thunk{}}
	e.attrset(node, inner, up, inner.names)
	return inner
}

// attrset reads the entries of node into attrs. The names of `inherit x;` come from
// outer.
func (e *evaluator) attrset(node syntax.Node, env, outer *env, attrs map[string]*thunk) *set {
	s := &set{attrs: attrs}
	for _, entry := range node.Entries() {
		if entry.Kind() == "binding" {
			names := entry.ChildByFieldName("attrpath").NamedChildren()
			e.define(s, names, env, &thunk{node: entry.ChildByFieldName("expression"), env: env})
			continue
		}
		var from *thunk
		if entry.Kind() == "inherit_from" {
			from = &thunk{node: entry.ChildByFieldName("expression"), env: env}
		}
		for _, attr := range entry.ChildByFieldName("attrs").NamedChildren() {
			if name, ok := syntax.StaticName(attr); ok {
				s.attrs[name] = &thunk{node: attr, env: outer, from: from}
			}
		}
	}
	return s
}

// define sets the attribute at the path names, as `a.b.c = value;` does.
func (e *evaluator) define(s *set, names []syntax.Node, env *env, value *thunk) {
	for i, node := range names {
		name, ok := e.attrName(node, env)
		if !ok {
			s.open = true
			return
		}
		old := s.attrs[name]
		if i == len(names)-1 {
			if old != nil {
				value = &thunk{merged: []*thunk{old, value}}
			}
			s.attrs[name] = value
			return
		}
		if old != nil && old.state == done {
			if inner, ok := old.value.(*set); ok {
				s = inner
				continue
			}
		}
		inner := &set{attrs: map[string]*thunk{}}
		s.attrs[name] = known(inner)
		if old != nil {
			s.attrs[name] = &thunk{merged: []*thunk{old, known(inner)}}
		}
		s = inner
	}
}

// attrName returns the name that a segment of an attribute path has.
func (e *evaluator) attrName(node syntax.Node, env *env) (string, bool) {
	if name, ok := syntax.StaticName(node); ok {
		return name, true
	}
	var v value
	switch node.Kind() {
	case "interpolation":
		v = e.eval(node.ChildByFieldName("expression"), env)
	case "string_expression":
		v = e.eval(node, env)
	}
	t, ok := v.(text)
	return t.s, ok && t.exact && t.s != ""
}

// name returns the value of a variable.
func (e *evaluator) name(name string, scope *env) value {
	if t := lexical(name, scope); t != nil {
		if t.unsure {
			return nil
		}
		return e.force(t)
	}
	switch name {
	case "true", "false", "null":
		return constant(name)
	case "builtins":
		return outside{path: []string{name}}
	}
	if arity[name] > 0 && globalNames[name] {
		return native{name: name}
	}
	for s := scope; s != nil; s = s.up {
		if s.with == nil {
			continue
		}
		switch from := e.force(s.with).(type) {
		case *set:
			if from.attrs[name] != nil {
				return e.selectName(from, name)
			}
		case outside:
			if !from.lib {
				continue
			}
			v := e.selectName(from, name)
			if o, ok := v.(outside); !ok || libSets[strings.Join(o.path, ".")] {
				return v
			}
		}
	}
	return fromOutside(name)
}

// lexical returns what a let, a rec set or a parameter defines name as.
func lexical(name string, scope *env) *thunk {
	for s := scope; s != nil; s = s.up {
		if t := s.names[name]; t != nil {
			return t
		}
	}
	return nil
}

func fromOutside(name string) value {
	if name == "lib" {
		return outside{lib: true}
	}
	return outside{path: []string{name}}
}

func (e *evaluator) selection(node syntax.Node, env *env) value {
	v := e.eval(node.ChildByFieldName("expression"), env)
	fallback := node.ChildByFieldName("default")
	for _, segment := range node.ChildByFieldName("attrpath").NamedChildren() {
		name, ok := e.attrName(segment, env)
		if !ok {
			return nil
		}
		if s, isSet := v.(*set); isSet && !fallback.IsZero() && s.attrs[name] == nil {
			if s.open || s.rest != nil {
				return nil
			}
			return e.eval(fallback, env)
		}
		v = e.selectName(v, name)
	}
	if _, ok := v.(outside); ok && !fallback.IsZero() {
		return nil
	}
	return v
}

func (e *evaluator) selectName(v value, name string) value {
	switch v := v.(type) {
	case *set:
		t := v.attrs[name]
		if t == nil && v.rest != nil {
			return e.selectName(v.rest, name)
		}
		if t == nil || t.unsure {
			return nil
		}
		if file := e.files[v]; file != "" && name == "options" && e.placing {
			e.result.Parts = append(e.result.Parts, file)
		}
		return e.force(t)
	case outside:
		return selectOutside(v, name)
	}
	return nil
}

func selectOutside(o outside, name string) value {
	path := append(slices.Clip(o.path), name)
	if o.lib {
		return library(path)
	}
	if len(o.path) == 0 {
		return fromOutside(name)
	}
	last := o.path[len(o.path)-1]
	if name == "lib" && (last == "pkgs" || last == "args" || strings.HasPrefix(last, "nixpkgs")) {
		return outside{lib: true}
	}
	if len(o.path) == 1 && last == "builtins" && arity[name] > 0 {
		return native{name: name}
	}
	return outside{path: path}
}

func (e *evaluator) hasAttr(node syntax.Node, env *env) value {
	v := e.eval(node.ChildByFieldName("expression"), env)
	for _, segment := range node.ChildByFieldName("attrpath").NamedChildren() {
		s, isSet := v.(*set)
		name, ok := e.attrName(segment, env)
		if !isSet || !ok {
			return nil
		}
		t := s.attrs[name]
		if t == nil && !s.open && s.rest == nil {
			return constant("false")
		}
		if t == nil || t.unsure {
			return nil
		}
		v = e.force(t)
	}
	return constant("true")
}

// condition returns one branch if the condition is known. Otherwise a set has the
// attributes of both branches.
func (e *evaluator) condition(node syntax.Node, env *env) value {
	yes, no := node.ChildByFieldName("consequence"), node.ChildByFieldName("alternative")
	switch e.eval(node.ChildByFieldName("condition"), env) {
	case constant("true"):
		return e.eval(yes, env)
	case constant("false"):
		return e.eval(no, env)
	}
	a, ok := e.eval(yes, env).(*set)
	b, ok2 := e.eval(no, env).(*set)
	if !ok || !ok2 {
		return nil
	}
	both := &set{attrs: map[string]*thunk{}, open: a.open || b.open, option: a.option && b.option}
	for _, s := range []*set{a, b} {
		for name, t := range s.attrs {
			both.attrs[name] = unsureOf(t)
		}
	}
	return both
}

func unsureOf(t *thunk) *thunk {
	c := *t
	c.unsure = true
	if t.state == running {
		c.state, c.value = done, nil
	}
	return &c
}

func (e *evaluator) operation(operator string, left, right *thunk) value {
	switch operator {
	case "//":
		return e.update(e.force(left), e.force(right))
	case "++":
		return e.concat([]*thunk{left, right})
	case "+":
		a, ok := e.force(left).(text)
		b, ok2 := e.force(right).(text)
		if ok && ok2 {
			return text{a.s + b.s, a.exact && b.exact}
		}
	case "==":
		return equal(e.force(left), e.force(right))
	case "!=":
		return not(equal(e.force(left), e.force(right)))
	case "&&", "||":
		decides := constant("false")
		if operator == "||" {
			decides = "true"
		}
		a, ok := e.force(left).(constant)
		b, ok2 := e.force(right).(constant)
		if a == decides || b == decides {
			return decides
		}
		if ok && ok2 {
			return a
		}
	}
	return nil
}

func not(v value) value {
	switch v {
	case constant("true"):
		return constant("false")
	case constant("false"):
		return constant("true")
	}
	return nil
}

func equal(a, b value) value {
	for _, v := range []value{a, b} {
		switch v := v.(type) {
		case text:
			if !v.exact {
				return nil
			}
		case constant:
		case *set, list, function, native, filePath:
			// Only null and strings are compared with these in practice.
			if _, ok := b.(constant); !ok {
				return nil
			}
		default:
			return nil
		}
	}
	switch a.(type) {
	case text, constant:
		if a == b {
			return constant("true")
		}
	}
	return constant("false")
}

// update is `left // right`.
func (e *evaluator) update(left, right value) value {
	if o, ok := left.(outside); ok && o.lib && len(o.path) == 0 {
		if r, ok := right.(*set); ok {
			return &set{attrs: r.attrs, open: r.open, rest: left}
		}
		return left
	}
	if t, ok := left.(*optionType); ok {
		return e.renamedType(t, right)
	}
	l, ok := left.(*set)
	r, ok2 := right.(*set)
	if !ok && !ok2 {
		return nil
	}
	if !ok {
		return &set{attrs: r.attrs, open: true, option: r.option}
	}
	out := &set{attrs: map[string]*thunk{}, open: l.open, rest: l.rest, option: l.option}
	for name, t := range l.attrs {
		if !ok2 || r.open {
			t = unsureOf(t)
		}
		out.attrs[name] = t
	}
	if !ok2 {
		out.open = true
		return out
	}
	out.open = out.open || r.open
	out.option = out.option || r.option
	if out.rest == nil {
		out.rest = r.rest
	}
	for name, t := range r.attrs {
		out.attrs[name] = t
	}
	return out
}

// mergeAll joins sets as `a.b = 1; a.c = 2;` and mkMerge do. The last one wins where
// they are not all sets.
func (e *evaluator) mergeAll(parts []*thunk) value {
	out := &set{attrs: map[string]*thunk{}}
	var last value
	for _, part := range parts {
		v := e.force(part)
		if v == nil {
			out.open = true
			continue
		}
		last = v
		s, ok := v.(*set)
		if !ok || s.option {
			out = nil
			break
		}
		out.open = out.open || s.open
		for name, t := range s.attrs {
			if old := out.attrs[name]; old != nil {
				t = &thunk{merged: []*thunk{old, t}, unsure: old.unsure || t.unsure}
			}
			out.attrs[name] = t
		}
	}
	if out == nil {
		return last
	}
	return out
}

func (e *evaluator) concat(lists []*thunk) value {
	var out list
	for _, part := range lists {
		l, ok := e.force(part).(list)
		out.items = append(out.items, l.items...)
		out.open = out.open || l.open || !ok
	}
	return out
}

func (e *evaluator) apply(f value, argument *thunk) value {
	switch f := f.(type) {
	case function:
		return e.call(f, argument, true)
	case native:
		args := append(slices.Clip(f.args), argument)
		if len(args) < arity[f.name] {
			return native{f.name, args}
		}
		return e.native(f.name, args)
	case outside:
		if n := len(f.path); n > 2 && f.path[n-3] == "pkgs" && f.path[n-2] == "formats" && formats[f.path[n-1]] != "" {
			return &set{attrs: map[string]*thunk{"type": known(&optionType{text: formats[f.path[n-1]], class: "conjunction"})}, open: true}
		}
		if helper := e.helper(f); helper != nil {
			return e.apply(helper, argument)
		}
		if len(f.path) > 0 && callsFiles(f.path[len(f.path)-1]) {
			if _, ok := e.force(argument).(filePath); ok {
				return native{"callPackage", []*thunk{argument}}
			}
		}
	case several:
		return e.applyEach(f, argument)
	}
	return nil
}

// call returns the body of f for an argument. A parameter that the argument leaves
// open keeps its name as a value from outside.
func (e *evaluator) call(f function, argument *thunk, called bool) value {
	inner := &env{up: f.env, src: f.env.src, names: map[string]*thunk{}, called: called}
	if name := f.node.ChildByFieldName("universal"); !name.IsZero() {
		inner.names[name.Text()] = argument
	}
	formals := f.node.ChildByFieldName("formals")
	if !formals.IsZero() {
		given, _ := e.force(argument).(*set)
		for _, formal := range formals.NamedChildren() {
			name := formal.ChildByFieldName("name").Text()
			if formal.Kind() != "formal" || name == "" {
				continue
			}
			inner.names[name] = e.parameter(given, name, formal.ChildByFieldName("default"), inner)
		}
	}
	v := e.eval(f.node.ChildByFieldName("body"), inner)
	if f.node == syntax.Unwrap(f.env.src.Tree.Body()) {
		e.ofFile(v, f.env.src)
	}
	return v
}

// ofFile notes that v is the value of a file.
func (e *evaluator) ofFile(v value, src *Source) {
	if s, ok := v.(*set); ok {
		e.files[s] = src.Path
	}
}

func (e *evaluator) parameter(given *set, name string, fallback syntax.Node, scope *env) *thunk {
	switch {
	case given == nil:
		return known(fromOutside(name))
	case given.attrs[name] != nil:
		return given.attrs[name]
	case given.rest != nil:
		return known(e.selectName(given.rest, name))
	case given.open || fallback.IsZero():
		return known(nil)
	}
	return &thunk{node: fallback, env: scope}
}

// opened applies a function to arguments that nobody knows, as the module system does
// for a module.
func (e *evaluator) opened(v value) value {
	for range 4 {
		f, ok := v.(function)
		if !ok {
			break
		}
		v = e.call(f, known(outside{}), false)
	}
	return v
}

// envAt returns the scope around node, with the functions around it applied to
// arguments that nobody knows.
func (e *evaluator) envAt(src *Source, node syntax.Node) *env {
	parent := node.Parent()
	if parent.IsZero() {
		return &env{src: src}
	}
	up := e.envAt(src, parent)
	switch parent.Kind() {
	case "let_expression", "rec_attrset_expression", "let_attrset_expression":
	case "with_expression":
		if parent.ChildByFieldName("body") != node {
			return up
		}
	case "function_expression":
	default:
		return up
	}
	if inner := e.envs[parent]; inner != nil {
		return inner
	}
	var inner *env
	if parent.Kind() == "function_expression" {
		inner = &env{up: up, src: src, names: map[string]*thunk{}}
		if name := parent.ChildByFieldName("universal"); !name.IsZero() {
			inner.names[name.Text()] = known(outside{})
		}
		for _, formal := range parent.ChildByFieldName("formals").NamedChildren() {
			if name := formal.ChildByFieldName("name").Text(); name != "" {
				inner.names[name] = known(fromOutside(name))
			}
		}
	} else {
		inner = e.bodyEnv(parent, up)
	}
	e.envs[parent] = inner
	return inner
}
