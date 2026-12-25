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
	// textValue is a string: parts, with something unknown between each two.
	textValue
	// boolValue is true if name is "true".
	boolValue
	// listValue has args for elements, and others for more of them, see list.
	listValue
	// updateValue is `args[0] // args[1]`.
	updateValue
	// deepValue is `recursiveUpdate args[0] args[1]`.
	deepValue
	// namesValue has the value args[1] for every name in the list args[0].
	namesValue
	// mappedValue has the value args[1] name for every name in the list args[0].
	mappedValue
	// eachSystemValue is flake-utils' eachSystem args[0] args[1].
	eachSystemValue
	// ofSystemValue is the attribute name of an eachSystemValue, which has a system
	// next.
	ofSystemValue
	// maybeValue is args[0] or an empty set.
	maybeValue
	// eitherValue is args[0] or args[1].
	eitherValue
	// neverValue is what `throw` gives.
	neverValue
	// mapAttrsValue, filterValue and removeValue are the functions with these names,
	// for args[0] and args[1].
	mapAttrsValue
	filterValue
	removeValue
	// attrListValue is `listToAttrs args[0]`.
	attrListValue
	// pairValue is `{ name = args[0]; value = args[1]; }`.
	pairValue
	// folderValue is what readDir says about the directory name.
	folderValue
	// moduleValue is the outputs made by the flake-parts module args[0].
	moduleValue
	// pathValue is a path literal, and fileValue an import of one applied to args.
	pathValue
	fileValue
)

type value struct {
	kind   valueKind
	node   syntax.Node
	env    *frame
	args   []value
	name   string        // outsideValue, and what the kind says
	parts  []string      // textValue
	others []value       // listValue
	set    *attrset.Set  // setValue
	defs   []attrset.Def // setValue made from dotted names
	tail   []syntax.Node // tailValue
	file   File          // pathValue, fileValue
	rest   []string      // names selected from a fileValue
}

// frame binds the parameters of one function while its body is looked at.
type frame struct {
	scope  syntax.Range // of the function
	arg    value
	parent *frame
	source *source
}

// source is a file that a walker reads. Its outermost frame binds nothing.
type source struct {
	path string // "" when it is the only file
	file *scopes.File
	body syntax.Node
	top  *frame
}

func newSource(path string, body syntax.Node, file *scopes.File) *source {
	s := &source{path: path, file: file, body: body}
	s.top = &frame{source: s}
	return s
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
	in      *source
	at      syntax.Range
	named   bool
	spelled bool
	value   value
	// maybe is set when the name can be missing, but is defined here if it exists.
	maybe bool
}

// maxFuel bounds the expressions one question visits. `f = x: f x;` never ends.
// maxFilesFuel is for a walker that goes on in other files.
const (
	maxFuel      = 3000
	maxFilesFuel = 200_000
)

type walker struct {
	fuel int
	sets map[syntax.Node]*attrset.Set
	seen map[expression]value

	// enter returns the file at path. It is nil for a walker that stays in one file
	// and leaves the names of others in value.rest.
	enter   func(path string) *source
	readDir ReadDir
}

// expression is a lazyValue somebody looked at.
type expression struct {
	node syntax.Node
	env  *frame
}

func newWalker() *walker {
	return &walker{fuel: maxFuel, sets: map[syntax.Node]*attrset.Set{}, seen: map[expression]value{}}
}

// force looks at a value until its kind is known.
func (w *walker) force(v value) value {
	var passed []expression
	for v.kind == lazyValue || v.kind == callValue {
		if w.fuel--; w.fuel <= 0 {
			return value{}
		}
		if v.kind == callValue {
			v = w.apply(v.args[0], v.args[1])
			continue
		}
		at := expression{v.node, v.env}
		if known, ok := w.seen[at]; ok {
			v = known
			break
		}
		passed = append(passed, at)
		v = w.look(syntax.Unwrap(v.node), v.env)
	}
	if w.fuel > 0 {
		for _, at := range passed {
			w.seen[at] = v
		}
	}
	return v
}

// open is force, and goes on in the file that v is an import of.
func (w *walker) open(v value) value {
	for v = w.force(v); v.kind == fileValue && w.enter != nil; v = w.force(v) {
		if w.fuel--; w.fuel <= 0 || v.file.path == "" {
			return value{}
		}
		in := w.enter(v.file.path)
		if in == nil {
			return value{}
		}
		args := v.args
		v = lazy(in.body, in.top)
		for _, arg := range args {
			v = call(v, arg)
		}
	}
	return v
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
			v := value{kind: pathValue, file: File{Ref: ref}}
			if env.source.path != "" {
				v.file.path = target(env.source.path, v.file)
			}
			return v
		}
	case "string_expression", "indented_string_expression":
		return value{kind: textValue, node: node, env: env, parts: w.stringParts(node, env)}
	case "if_expression":
		return w.conditional(node, env)
	case "unary_expression", "has_attr_expression":
		if is, known := w.condition(node, env); known {
			return truth(is)
		}
	case "binary_expression":
		left, right := lazy(node.ChildByFieldName("left"), env), lazy(node.ChildByFieldName("right"), env)
		switch node.ChildByFieldName("operator").Text() {
		case "//":
			return value{kind: updateValue, args: []value{left, right}}
		case "+":
			if v, ok := w.plus(left, right); ok {
				return v
			}
		case "==", "!=", "&&", "||", "->":
			if is, known := w.condition(node, env); known {
				return truth(is)
			}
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
	set, ok := w.sets[node]
	if !ok {
		if set = attrset.Of(node); set == nil {
			set = attrset.OfLet(node)
		}
		w.sets[node] = set
	}
	return set
}

// variable returns the value of the name used at pos.
func (w *walker) variable(pos syntax.Position, env *frame) value {
	r := env.source.file.ReferenceAt(pos)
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
		from := w.open(lazy(s.Env, env))
		if from.kind == outsideValue {
			break
		}
		hits, known := w.step(from, r.Name)
		if len(hits) == 1 && known && !hits[0].maybe {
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
	for ; env != nil && (env.parent == nil || env.scope != b.DefScope.Range); env = env.parent {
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
	arg := w.open(env.arg)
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
	if other := node.ChildByFieldName("default"); !other.IsZero() {
		hits, known := w.selected(node, env)
		switch {
		case len(hits) == 1 && known && !hits[0].maybe:
			return hits[0].value
		case len(hits) == 0 && known:
			return lazy(other, env)
		}
		return value{node: node, env: env}
	}
	v := lazy(node.ChildByFieldName("expression"), env)
	for _, segment := range node.ChildByFieldName("attrpath").NamedChildren() {
		name, ok := w.segment(segment, env)
		if v = w.open(v); v.kind == outsideValue {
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
	if v = w.open(v); v.kind == outsideValue {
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
		return lazy(f.node.ChildByFieldName("body"), &frame{scope: f.node.Range(), arg: arg, parent: f.env, source: f.env.source})
	case fileValue:
		if len(f.rest) == 0 {
			f.file.Args++
			f.args = append(slices.Clip(f.args), arg)
			return f
		}
	case outsideValue:
		f.args = append(slices.Clip(f.args), arg)
		return w.library(f)
	}
	return value{}
}

// step finds name in v. With known, the hits are all there is, so no hits mean
// that v has no such name. Without it v may have the name: any hits are where it
// must be if so, which is in another file.
func (w *walker) step(v value, name string) (hits []hit, known bool) {
	if v = w.open(v); w.fuel <= 0 {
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
		return nil, !mayBe(w.nameParts(v.tail[0], v.env), name)
	case updateValue:
		hits, known = w.step(v.args[1], name)
		if !known {
			return nil, false
		} else if len(hits) > 0 && !maybes(hits) {
			return hits, true
		}
		under, known := w.step(v.args[0], name)
		switch {
		case len(hits) == 0:
			return under, known
		case known && len(under) == 0:
			return hits, true
		}
		return nil, false // either of the two
	case deepValue:
		return w.stepDeep(v.args[0], v.args[1], name)
	case maybeValue:
		hits, known = w.step(v.args[0], name)
		return maybe(hits), known
	case eitherValue:
		one, known := w.step(v.args[0], name)
		other, both := w.step(v.args[1], name)
		if !known || !both || len(one) > 0 && len(other) > 0 {
			return nil, false
		}
		return maybe(append(one, other...)), true
	case mapAttrsValue:
		hits, known = w.step(v.args[1], name)
		hits = slices.Clone(hits)
		for i := range hits {
			hits[i].value = call(call(v.args[0], text(name)), hits[i].value)
		}
		return hits, known
	case filterValue:
		return w.stepFilter(v.args[0], v.args[1], name)
	case removeValue:
		if found, known := w.holds(v.args[1], name); found && known {
			return nil, true
		} else if !known {
			return nil, false
		}
		return w.step(v.args[0], name)
	case attrListValue:
		return w.stepList(v.args[0], name)
	case pairValue:
		switch name {
		case "name":
			return []hit{{value: v.args[0]}}, true
		case "value":
			return []hit{{value: v.args[1]}}, true
		}
		return nil, true
	case folderValue:
		entries, ok := w.readDir(v.name)
		if kind, found := entries[name]; found {
			return []hit{{value: text(kind)}}, true
		}
		return nil, ok
	case namesValue:
		found, known := w.lists(v.args[0], name)
		if found {
			return []hit{{value: v.args[1]}}, true
		}
		return nil, known
	case mappedValue:
		found, known := w.lists(v.args[0], name)
		if found {
			return []hit{{value: call(v.args[1], nameText(name))}}, true
		}
		return nil, known
	case eachSystemValue:
		if name == "hydraJobs" {
			return nil, false // flake-utils puts the system last here
		}
		hits, known := w.step(call(v.args[1], unknownArg), name)
		hits = slices.Clone(hits)
		for i := range hits {
			hits[i].value = value{kind: ofSystemValue, name: name, args: v.args}
		}
		if len(hits) > 1 {
			hits = hits[:1]
		}
		return hits, known
	case ofSystemValue:
		if found, known := w.lists(v.args[0], name); !found {
			return nil, known
		}
		hits, known := w.step(call(v.args[1], nameText(name)), v.name)
		hits = slices.Clone(hits)
		for i := range hits {
			hits[i] = hit{value: hits[i].value, maybe: hits[i].maybe}
		}
		return hits, known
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
	if found, known = w.holds(names, name); !known && isSystem(name) {
		return true, true
	}
	return found, known
}

// holds reports whether a list of names has name in it.
func (w *walker) holds(names value, name string) (found, known bool) {
	elements, known := w.elements(names)
	for _, element := range elements {
		parts, ok := w.parts(element)
		switch {
		case ok && len(parts) == 1 && sameName(parts[0], name):
			return true, true
		case !ok || len(parts) > 1 && mayBe(parts, name):
			known = false
		}
	}
	return false, known
}

// text returns the value of a string of which everything is known.
func (w *walker) text(v value) (string, bool) {
	parts, ok := w.parts(v)
	if !ok || len(parts) != 1 {
		return "", false
	}
	return parts[0], true
}

// segment returns the name that a part of a path like `a.${b}` has.
func (w *walker) segment(node syntax.Node, env *frame) (string, bool) {
	if name, ok := syntax.StaticName(node); ok {
		return name, true
	}
	return w.text(value{kind: textValue, parts: w.nameParts(node, env)})
}

func (w *walker) stepSet(v value, name string) (hits []hit, known bool) {
	if attr, rest := v.set.Lookup([]string{name}); attr != nil && len(rest) == 0 {
		return []hit{{in: v.env.source, at: attr.Defs[0].Name.Range(), named: true, value: w.attribute(attr, v.env)}}, true
	}
	if name == AnySystem {
		for _, attr := range v.set.Attrs {
			if isSystem(attr.Name) {
				hits = append(hits, hit{in: v.env.source, at: attr.Defs[0].Name.Range(), named: true, value: w.attribute(attr, v.env)})
			}
		}
	}
	if !v.set.Incomplete {
		return hits, true
	}
	// The set has computed names, which attrset leaves out.
	known = !v.set.Broken()
	w.computed(v, func(names []syntax.Node, expr syntax.Node) {
		if h, ok := w.stepTail(names, expr, v.env, name); ok {
			hits = append(hits, h)
		} else if parts := w.nameParts(names[0], v.env); len(parts) > 1 && mayBe(parts, name) {
			known = false
		}
	})
	return hits, known || len(hits) > 0
}

// computed calls found for each path in the set v that starts with a computed name.
func (w *walker) computed(v value, found func(names []syntax.Node, expr syntax.Node)) {
	if !v.set.Incomplete {
		return
	}
	check := func(names []syntax.Node, expr syntax.Node) {
		if len(names) == 0 || w.fuel <= 0 {
			return
		}
		if _, static := syntax.StaticName(names[0]); static {
			return
		}
		w.fuel--
		found(names, expr)
	}
	inside := func(set syntax.Node) {
		for _, entry := range set.Entries() {
			if binding, ok := syntax.AsBinding(entry); ok {
				check(binding.AttrPath().NamedChildren(), binding.Expression())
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
		check(path.NamedChildren()[at+1:], def.Entry.ChildByFieldName("expression"))
	}
}

// stepTail matches name with the first of names. A computed one matches when its
// text is known, or when a system is wanted.
func (w *walker) stepTail(names []syntax.Node, expr syntax.Node, env *frame, name string) (hit, bool) {
	got, ok := w.segment(names[0], env)
	if ok && !sameName(got, name) || !ok && (!isSystem(name) || !mayBe(w.nameParts(names[0], env), name)) {
		return hit{}, false
	}
	v := lazy(expr, env)
	if len(names) > 1 {
		v = value{kind: tailValue, node: expr, env: env, tail: names[1:]}
	}
	return hit{in: env.source, at: names[0].Range(), named: true, value: v}, true
}

// stepDeep is step for recursiveUpdate, which joins the sets both sides have.
func (w *walker) stepDeep(left, right value, name string) ([]hit, bool) {
	r, known := w.step(right, name)
	if !known {
		return nil, false
	}
	l, known := w.step(left, name)
	if name == AnySystem && len(r) > 0 && len(l) > 0 {
		return append(slices.Clip(l), r...), known // each for its own systems
	}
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
