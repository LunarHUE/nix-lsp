package outputs

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// value.go evaluates as much of a file as it takes to find a name in a set. It
// knows local functions and the few library functions that flakes are built with.

type valueKind int

const (
	unknownValue valueKind = iota
	// lazyValue is an expression nobody looked at yet: node in env.
	lazyValue
	// callValue applies args[0] to args[1], not looked at yet either.
	callValue
	// outsideValue comes from outside the file. All that is known is the last name
	// it was selected by, and the args it was applied to.
	outsideValue
	// setValue is a literal attribute set, or one built from dotted names.
	setValue
	// tailValue is what is left of one dotted name: names, bound to node.
	tailValue
	// functionValue is node, a function in this file.
	functionValue
	// updateValue is `args[0] // args[1]`.
	updateValue
	// deepValue is `recursiveUpdate args[0] args[1]`.
	deepValue
	// namesValue has the value args[1] for every name in the list args[0].
	namesValue
	// eachSystemValue is flake-utils' eachSystem args[0] args[1].
	eachSystemValue
	// moduleValue is the outputs made by the flake-parts module args[0].
	moduleValue
	// pathValue is a path literal, and fileValue an import of one.
	pathValue
	fileValue
)

type value struct {
	kind valueKind
	node syntax.Node
	env  *frame
	args []value
	name string        // outsideValue
	set  *attrset.Set  // setValue
	defs []attrset.Def // setValue made from dotted names
	tail []syntax.Node // tailValue
	file File          // pathValue, fileValue
	rest []string      // names selected from a fileValue
}

// frame binds the parameters of one function while its body is looked at.
type frame struct {
	scope  syntax.Range // of the function
	arg    value
	parent *frame
}

// unknownArg is an argument that the caller of the file passes.
var unknownArg = value{kind: outsideValue}

func lazy(node syntax.Node, env *frame) value { return value{kind: lazyValue, node: node, env: env} }

func call(function, arg value) value {
	return value{kind: callValue, args: []value{function, arg}}
}

// hit is one place that defines a name, and the value it has there. named is
// false when no name in this file spells it, as with genAttrs. Find then keeps the
// name before it, and spelled tells the two apart.
type hit struct {
	at      syntax.Range
	named   bool
	spelled bool
	value   value
}

// maxFuel bounds the expressions one question visits. `f = x: f x;` never ends.
const maxFuel = 3000

type walker struct {
	file *scopes.File
	fuel int
	sets map[int]*attrset.Set // by start byte, for this one question
}

func newWalker(file *scopes.File) *walker {
	return &walker{file: file, fuel: maxFuel, sets: make(map[int]*attrset.Set)}
}

// force looks at a value until its kind is known.
func (w *walker) force(v value) value {
	for {
		if v.kind != lazyValue && v.kind != callValue {
			return v
		}
		if w.fuel--; w.fuel <= 0 {
			return value{}
		}
		if v.kind == callValue {
			v = w.apply(v.args[0], v.args[1])
		} else {
			v = w.look(syntax.Unwrap(v.node), v.env)
		}
	}
}

func (w *walker) look(node syntax.Node, env *frame) value {
	if function, argument, ok := syntax.Application(node); ok {
		return call(lazy(function, env), lazy(argument, env))
	}
	switch node.Kind() {
	case "variable_expression":
		return w.variable(node.Range().Start, env)
	case "select_expression":
		return w.selection(node, env)
	case "attrset_expression", "rec_attrset_expression":
		return value{kind: setValue, node: node, env: env, set: w.literal(node)}
	case "function_expression":
		return value{kind: functionValue, node: node, env: env}
	case "path_expression":
		if ref, ok := relativePath(node); ok {
			return value{kind: pathValue, file: File{Ref: ref}}
		}
	case "binary_expression":
		if node.ChildByFieldName("operator").Text() == "//" {
			return value{kind: updateValue, args: []value{
				lazy(node.ChildByFieldName("left"), env), lazy(node.ChildByFieldName("right"), env)}}
		}
	}
	return value{node: node, env: env}
}

func relativePath(node syntax.Node) (imports.Ref, bool) {
	text := node.Text()
	if len(node.NamedChildren()) > 0 && strings.Contains(text, "${") || !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "../") {
		return imports.Ref{}, false
	}
	return imports.Ref{Literal: text, Range: node.Range()}, true
}

// literal returns the merged names of a set or let node.
func (w *walker) literal(node syntax.Node) *attrset.Set {
	set, ok := w.sets[node.StartByte()]
	if !ok {
		if set = attrset.Of(node); set == nil {
			set = attrset.OfLet(node)
		}
		w.sets[node.StartByte()] = set
	}
	return set
}

// variable returns the value of the name used at pos.
func (w *walker) variable(pos syntax.Position, env *frame) value {
	r := w.file.ReferenceAt(pos)
	if r == nil || r.Range.Start != pos {
		return value{}
	}
	if r.Target == nil {
		return w.fromWith(r, env)
	}
	switch r.Target.Kind {
	case scopes.Builtin:
		return value{kind: outsideValue, name: r.Name}
	case scopes.Param, scopes.FormalParam, scopes.AtPattern:
		return w.parameter(r.Target, env)
	}
	container := r.Target.Entry().Parent().Parent()
	attr, rest := w.literal(container).Lookup([]string{r.Name})
	if attr == nil || len(rest) > 0 {
		return value{}
	}
	return w.attribute(attr, env)
}

// fromWith looks an unbound name up in the `with` sets around it.
func (w *walker) fromWith(r *scopes.Reference, env *frame) value {
	for s := r.Scope; s != nil; s = s.Parent {
		if s.Kind != scopes.ScopeWith {
			continue
		}
		if w.fuel--; w.fuel <= 0 {
			return value{}
		}
		from := w.force(lazy(s.Env, env))
		if from.kind == outsideValue {
			break
		}
		hits, known := w.step(from, r.Name)
		if len(hits) == 1 && known {
			return hits[0].value
		}
		if len(hits) > 0 || !known {
			return value{}
		}
	}
	return value{kind: outsideValue, name: r.Name}
}

func (w *walker) parameter(b *scopes.Binding, env *frame) value {
	outside := value{kind: outsideValue, name: b.Name}
	for ; env != nil && env.scope != b.DefScope.Range; env = env.parent {
		if w.fuel--; w.fuel <= 0 {
			return value{}
		}
	}
	if env == nil {
		return outside
	}
	if b.Kind != scopes.FormalParam {
		if env.arg.kind == outsideValue && env.arg.name == "" {
			return outside
		}
		return env.arg
	}
	arg := w.force(env.arg)
	if arg.kind == outsideValue {
		return outside
	}
	hits, known := w.step(arg, b.Name)
	switch {
	case len(hits) == 1 && known:
		return hits[0].value
	case len(hits) == 0 && known && !b.Value.IsZero():
		return lazy(b.Value, env)
	}
	return value{}
}

// attribute returns the value of one name of a literal set or let.
func (w *walker) attribute(attr *attrset.Attr, env *frame) value {
	def := attr.Defs[0]
	if attr.Set != nil {
		return value{kind: setValue, node: def.Value, env: env, set: attr.Set, defs: attr.Defs}
	}
	switch def.Entry.Kind() {
	case "inherit":
		return w.variable(def.Name.Range().Start, env)
	case "inherit_from":
		return w.selectName(lazy(def.Entry.ChildByFieldName("expression"), env), attr.Name)
	}
	return lazy(def.Value, env)
}

func (w *walker) selection(node syntax.Node, env *frame) value {
	if !node.ChildByFieldName("default").IsZero() {
		return value{node: node, env: env}
	}
	v := lazy(node.ChildByFieldName("expression"), env)
	for _, segment := range syntax.AttrPathOf(node.ChildByFieldName("attrpath")) {
		name, ok := segment.Static()
		if v = w.force(v); v.kind == outsideValue {
			v = value{kind: outsideValue, name: name}
		} else if ok {
			v = w.selectName(v, name)
		} else {
			return value{node: node, env: env}
		}
	}
	return v
}

// selectName returns the value of `v.name`, which the file claims to exist.
func (w *walker) selectName(v value, name string) value {
	if v = w.force(v); v.kind == outsideValue {
		return value{kind: outsideValue, name: name}
	}
	if hits, _ := w.step(v, name); len(hits) == 1 {
		return hits[0].value
	}
	return value{}
}

func (w *walker) apply(function, arg value) value {
	switch f := w.force(function); f.kind {
	case functionValue:
		return lazy(f.node.ChildByFieldName("body"), &frame{scope: f.node.Range(), arg: arg, parent: f.env})
	case fileValue:
		if len(f.rest) == 0 {
			f.file.Args++
			return f
		}
	case outsideValue:
		f.args = append(slices.Clip(f.args), arg)
		return w.library(f)
	}
	return value{}
}

// library returns the result of a known library function. The name is enough to
// recognize one, because nothing in this file defines it.
func (w *walker) library(f value) value {
	args := f.args
	switch f.name {
	case "import":
		if path := w.force(args[0]); path.kind == pathValue {
			path.kind = fileValue
			return path
		}
	case "eachDefaultSystem", "eachDefaultSystemMap":
		kind := eachSystemValue
		if f.name == "eachDefaultSystemMap" {
			kind = namesValue
		}
		return value{kind: kind, args: []value{{}, call(args[0], unknownArg)}}
	case "genAttrs", "eachSystem", "eachSystemMap", "recursiveUpdate", "mkFlake":
		if len(args) == 1 {
			return f
		}
		switch f.name {
		case "recursiveUpdate":
			return value{kind: deepValue, args: args}
		case "eachSystem":
			return value{kind: eachSystemValue, args: []value{args[0], call(args[1], unknownArg)}}
		case "mkFlake":
			// Only flake-parts takes the inputs first and then a module.
			if hits, _ := w.step(args[0], "inputs"); len(hits) == 1 {
				return value{kind: moduleValue, args: args[1:]}
			}
			return value{}
		}
		return value{kind: namesValue, args: []value{args[0], call(args[1], unknownArg)}}
	}
	return value{kind: outsideValue}
}

// step finds name in v. With known, the hits are all there is, so no hits mean
// that v has no such name. Without it v may have the name: any hits are where it
// must be if so, which is in another file.
func (w *walker) step(v value, name string) (hits []hit, known bool) {
	if v = w.force(v); w.fuel <= 0 {
		return nil, false
	}
	w.fuel--
	switch v.kind {
	case setValue:
		return w.stepSet(v, name)
	case tailValue:
		if h, ok := w.stepTail(v.tail, v.node, v.env, name); ok {
			return []hit{h}, true
		}
		_, static := syntax.StaticName(v.tail[0])
		return nil, static
	case updateValue:
		if hits, known = w.step(v.args[1], name); len(hits) > 0 && known {
			return hits, true
		} else if !known {
			return nil, false
		}
		return w.step(v.args[0], name)
	case deepValue:
		return w.stepDeep(v.args[0], v.args[1], name)
	case namesValue:
		found, known := w.lists(v.args[0], name)
		if found {
			return []hit{{value: v.args[1]}}, true
		}
		return nil, known
	case eachSystemValue:
		if name == "hydraJobs" {
			return nil, false // flake-utils puts the system last here
		}
		hits, known := w.step(v.args[1], name)
		return bySystem(v.args[0], hits), known
	case moduleValue:
		return w.stepModule(v.args[0], name)
	case fileValue:
		v.rest = append(slices.Clip(v.rest), name)
		return []hit{{value: v}}, false
	}
	return nil, false
}

// bySystem puts a system from the list systems before each value.
func bySystem(systems value, hits []hit) []hit {
	hits = slices.Clone(hits)
	for i, h := range hits {
		hits[i].value = value{kind: namesValue, args: []value{systems, h.value}}
	}
	return hits
}

// lists reports whether a list of names holds name. An unreadable list holds
// systems, because that is what flakes make them for.
func (w *walker) lists(names value, name string) (found, known bool) {
	list := w.force(names)
	if list.node.Kind() != "list_expression" {
		return isSystem(name), isSystem(name)
	}
	known = true
	for _, element := range list.node.NamedChildren() {
		got, ok := w.text(lazy(element, list.env))
		if !ok {
			known = false
		} else if sameName(got, name) {
			return true, true
		}
	}
	if !known && isSystem(name) {
		return true, true
	}
	return false, known
}

// text returns the value of a string without interpolation.
func (w *walker) text(v value) (string, bool) {
	node := w.force(v).node
	if node.Kind() != "string_expression" {
		return "", false
	}
	return syntax.StaticName(node)
}

func (w *walker) stepSet(v value, name string) (hits []hit, known bool) {
	if attr, rest := v.set.Lookup([]string{name}); attr != nil && len(rest) == 0 {
		return []hit{{at: attr.Defs[0].Name.Range(), named: true, value: w.attribute(attr, v.env)}}, true
	}
	if name == AnySystem {
		for _, attr := range v.set.Attrs {
			if isSystem(attr.Name) {
				hits = append(hits, hit{at: attr.Defs[0].Name.Range(), named: true, value: w.attribute(attr, v.env)})
			}
		}
	}
	if !v.set.Incomplete {
		return hits, true
	}
	// The set has computed names, which attrset leaves out.
	computed := func(names []syntax.Node, expr syntax.Node) {
		if len(names) == 0 || w.fuel <= 0 {
			return
		}
		if _, static := syntax.StaticName(names[0]); static {
			return
		}
		w.fuel--
		if h, ok := w.stepTail(names, expr, v.env, name); ok {
			hits = append(hits, h)
		}
	}
	inside := func(set syntax.Node) {
		for _, entry := range set.Entries() {
			if entry.Kind() == "binding" {
				computed(entry.ChildByFieldName("attrpath").NamedChildren(), entry.ChildByFieldName("expression"))
			}
		}
	}
	if len(v.defs) == 0 {
		inside(v.node)
	}
	for _, def := range v.defs {
		if !def.Value.IsZero() {
			inside(syntax.Unwrap(def.Value))
			continue
		}
		path := def.Entry.ChildByFieldName("attrpath")
		at := slices.Index(syntax.AttrPathOf(path), def.Name)
		computed(path.NamedChildren()[at+1:], def.Entry.ChildByFieldName("expression"))
	}
	return hits, len(hits) > 0
}

// stepTail matches name with the first of names. A computed one matches when its
// text is known, or when a system is wanted.
func (w *walker) stepTail(names []syntax.Node, expr syntax.Node, env *frame, name string) (hit, bool) {
	got, ok := syntax.StaticName(names[0])
	if !ok {
		got, ok = w.text(lazy(names[0].ChildByFieldName("expression"), env))
	}
	if ok && !sameName(got, name) || !ok && !isSystem(name) {
		return hit{}, false
	}
	v := lazy(expr, env)
	if len(names) > 1 {
		v = value{kind: tailValue, node: expr, env: env, tail: names[1:]}
	}
	return hit{at: names[0].Range(), named: true, value: v}, true
}

// stepDeep is step for recursiveUpdate, which joins the sets both sides have.
func (w *walker) stepDeep(left, right value, name string) ([]hit, bool) {
	r, known := w.step(right, name)
	if !known {
		return nil, false
	}
	l, known := w.step(left, name)
	switch {
	case len(r) == 0:
		return l, known
	case len(l) == 0 && known:
		return r, true
	case len(r) == 1 && len(l) <= 1:
		var under value
		if len(l) == 1 {
			under = l[0].value
		}
		joined := r[0]
		joined.value = value{kind: deepValue, args: []value{under, r[0].value}}
		return []hit{joined}, true
	}
	return nil, false
}
