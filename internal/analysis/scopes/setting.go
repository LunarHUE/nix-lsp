package scopes

import (
	"slices"
	"strconv"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// setting.go finds what the modules in a file set, how strongly, and which other files
// they load.

// Modules is what a file says as modules of NixOS, Home Manager or nix-darwin. It keeps
// nothing of the syntax tree.
type Modules struct {
	Settings []Setting
	Loads    []Load
}

// Setting is a place that sets an option.
type Setting struct {
	// Module is the module that it is in. Modules that are certainly used together count
	// as one. WholeFile is what the file returns, and other numbers only tell modules of
	// the same file apart.
	Module int
	Loc    []string
	Range  syntax.Range // of the names in front of the `=`
	Name   syntax.Range // of the last one
	// Value is the text of a short literal.
	Value string
	// Priority is the number of mkForce and the like. Of two, the lower one wins. It is 0
	// if the code does not say.
	Priority int
	// Depth is how many names of Loc are outside of the function that gives the
	// priority. It is that of Loc for a plain value.
	Depth int
	// Group is set for a set with names in it, which may be a part of the path of options
	// and not the value of one.
	Group bool
	// When has what must hold for the definition to count.
	When []Choice
}

// Load is an expression that takes the module of another file into Module.
type Load struct {
	Module int
	// Literal is the path as written, or "" if code puts it together between Start and End.
	Literal    string
	Start, End int
	When       []Choice
}

// WholeFile is the module that a file returns.
const WholeFile = 0

// Choice is a condition, or one side of something that has several.
type Choice struct {
	At   int    // where the code decides
	Side string // "" for a plain condition; two sides of one place exclude each other
}

// Imported is the side of a condition on elements of a list of modules, as in
// `lib.optionals isDarwin [ ./darwin.nix ]`.
const Imported = "imported"

// PlainPriority is the priority of a value without mkForce and the like.
const PlainPriority = 100

var priorities = map[string]int{
	"mkVMOverride": 10, "mkForce": 50, "mkImageMediaOverride": 60, "mkDefault": 1000, "mkOptionDefault": 1500,
}

const (
	// maxOptionNames is more names than any option has.
	maxOptionNames = 32
	maxChoices     = 16
	// maxNested bounds how far the reader follows names and operators.
	maxNested = 40
)

// place is where in a module an expression is.
type place struct {
	module int
	path   []string
	when   []Choice
	// top says that the expression is a whole module and not a part of one.
	top bool
	// written has the priorities around it.
	written []priority
	// ordered is set in mkBefore and the like, which must not have a priority inside.
	ordered bool
	// after are the sets to the right of a `//` that may replace names in this one.
	after []syntax.Node
}

type priority struct {
	number int // 0 if the code does not say
	depth  int
}

type moduleReader struct {
	file *File
	// modules numbers the modules other than the file, by where they are.
	modules map[string]int
	known   map[int]placed // by the start of a set
}

type placed struct {
	place
	ok bool
}

// ModulesOf returns what the modules in f set and load.
func (f *File) ModulesOf(tree *syntax.Tree) *Modules {
	r := &moduleReader{file: f, modules: map[string]int{}, known: map[int]placed{}}
	m := &Modules{}
	body := tree.Body()
	for body.Kind() == "function_expression" {
		body = body.ChildByFieldName("body")
	}
	add := func(l Load) { m.Loads = append(m.Loads, l) }
	r.loads(body, place{}, 0, add)
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "binding":
			r.binding(n, m, add)
		case "inherit", "inherit_from":
			r.inherit(n, m)
		}
		return true
	})
	return m
}

func (r *moduleReader) binding(n syntax.Node, m *Modules, add func(Load)) {
	names, value := syntax.AttrPathOf(n.ChildByFieldName("attrpath")), n.ChildByFieldName("expression")
	if len(names) == 0 || value.IsZero() {
		return
	}
	if isModuleList(n) {
		if at, ok := r.listed(n); ok {
			r.listLoads(value, at, 0, add)
		}
		return
	}
	if at, ok := r.moduleBinding(n); ok {
		r.loads(value, at, 0, add)
		return
	}
	at, ok := r.valueOf(n)
	if !ok {
		return
	}
	if len(at.path) == 1 && at.path[0] == "config" {
		r.loads(value, at, 0, add)
		return
	}
	if s, ok := r.setting(at, names[len(names)-1]); ok {
		s.Range = n.ChildByFieldName("attrpath").Range()
		r.read(value, at, &s)
		m.Settings = append(m.Settings, s)
	}
}

func (r *moduleReader) inherit(n syntax.Node, m *Modules) {
	set, ok := r.set(n.Parent().Parent())
	if !ok {
		return
	}
	for _, name := range syntax.AttrPathOf(n.ChildByFieldName("attrs")) {
		text, ok := name.Static()
		if !ok {
			continue
		}
		at, ok := r.below(set, []string{text})
		if !ok {
			continue
		}
		if s, ok := r.setting(at, name); ok {
			s.When = at.when
			m.Settings = append(m.Settings, s)
		}
	}
}

func (r *moduleReader) setting(at place, name syntax.AttrName) (Setting, bool) {
	loc := at.path
	switch loc[0] {
	case "options":
		return Setting{}, false
	case "config":
		loc = loc[1:]
	}
	// Submodules and small module systems have options such as `package`, and nothing
	// tells which system a file is for.
	return Setting{Module: at.module, Loc: loc, Range: name.Range(), Name: name.Range()}, len(loc) > 1
}

// ModulePath returns the names around set from the top of the module that it is in. It
// fails for a set that is not a part of a module as far as the code shows, such as the
// argument of a function.
func (f *File) ModulePath(set syntax.Node, name string) (path []string, ok bool) {
	r := &moduleReader{file: f}
	at, ok := r.set(set)
	if ok {
		at, ok = r.below(at, []string{name})
	}
	if !ok {
		return nil, false
	}
	return at.path[:len(at.path)-1], true
}

// set returns the place of a set with names.
func (r *moduleReader) set(n syntax.Node) (place, bool) {
	if k := n.Kind(); k != "attrset_expression" && k != "rec_attrset_expression" {
		return place{}, false
	}
	if at, known := r.known[n.StartByte()]; known {
		return at.place, at.ok
	}
	at, ok := r.placeOf(n)
	if r.known != nil {
		r.known[n.StartByte()] = placed{at, ok}
	}
	return at, ok
}

// valueOf returns the place of the value of a binding in a set.
func (r *moduleReader) valueOf(binding syntax.Node) (place, bool) {
	names, static := syntax.StaticPath(binding.ChildByFieldName("attrpath"))
	if !static {
		return place{}, false
	}
	at, ok := r.set(binding.Parent().Parent())
	if !ok {
		return place{}, false
	}
	return r.below(at, names)
}

// below returns the place of names in the set at.
func (r *moduleReader) below(at place, names []string) (place, bool) {
	for _, set := range at.after {
		switch has := r.has(set, names[0], 0); has {
		case hasIt, mayHaveIt:
			return place{}, false
		case hasIfTrue:
			// It is hidden when the other one counts.
			if at.when = with(at.when, Choice{syntax.Unwrap(set).StartByte(), "not"}); at.when == nil {
				return place{}, false
			}
		}
	}
	at.path = slices.Concat(at.path, names)
	at.top, at.after = false, nil
	return at, len(at.path) <= maxOptionNames
}

// with adds a choice, or returns nil if there are too many.
func with(when []Choice, c Choice) []Choice {
	if len(when) >= maxChoices {
		return nil
	}
	return append(slices.Clip(when), c)
}

// placeOf returns the place of an expression in the module around it.
func (r *moduleReader) placeOf(n syntax.Node) (at place, ok bool) {
	parent := n.Parent()
	if parent.IsZero() || parent.Parent().IsZero() {
		return place{top: true}, true
	}
	if function, argument, applied := syntax.Application(parent); applied {
		if argument != n {
			return place{}, false
		}
		return r.argument(parent, function, n)
	}
	switch parent.Kind() {
	case "parenthesized_expression":
		return r.placeOf(parent)
	case "let_expression", "with_expression", "assert_expression":
		if parent.ChildByFieldName("body") != n {
			return place{}, false
		}
		return r.placeOf(parent)
	case "function_expression":
		if parent.ChildByFieldName("body") != n {
			return place{}, false
		}
		at, ok = r.placeOf(parent)
		return at, ok && at.top
	case "if_expression":
		side := sideOf(parent, n)
		if side == "" {
			return place{}, false
		}
		return r.under(parent, Choice{parent.StartByte(), side})
	case "binary_expression":
		if parent.ChildByFieldName("operator").Text() != "//" {
			return place{}, false
		}
		left, right := parent.ChildByFieldName("left"), parent.ChildByFieldName("right")
		if left == n {
			if at, ok = r.placeOf(parent); ok {
				at.after = append(slices.Clip(at.after), right)
			}
			return at, ok
		}
		if wrapsAny(left) {
			return place{}, false // the result is still `mkIf`, and what is on the right gets lost
		}
		return r.placeOf(parent)
	case "list_expression":
		return r.elements(parent)
	case "binding":
		if at, ok := r.moduleBinding(parent); ok {
			return at, true
		}
		if k := parent.Parent().Parent().Kind(); k != "attrset_expression" && k != "rec_attrset_expression" {
			return place{}, false
		}
		return r.valueOf(parent)
	}
	return place{}, false
}

func sideOf(choice, n syntax.Node) string {
	switch n {
	case choice.ChildByFieldName("consequence"):
		return "then"
	case choice.ChildByFieldName("alternative"):
		return "else"
	}
	return ""
}

// under returns the place of n with one more condition.
func (r *moduleReader) under(n syntax.Node, c Choice) (place, bool) {
	at, ok := r.placeOf(n)
	if ok {
		at.when = with(at.when, c)
	}
	return at, ok && at.when != nil
}

// argument returns the place of n, which call gives to function.
func (r *moduleReader) argument(call, function, n syntax.Node) (place, bool) {
	name, wraps := wrapperOf(call, n)
	if !wraps {
		if r.libCall(call, "optionalAttrs", 2) {
			return r.under(call, Choice{At: call.StartByte()})
		}
		if r.libCall(call, "optional", 2) {
			at, ok := r.elements(call)
			if ok {
				at.when = with(at.when, Choice{call.StartByte(), Imported})
			}
			return at, ok && at.when != nil
		}
		return place{}, false
	}
	switch name {
	case "mkMerge":
		return place{}, false // it takes a list
	case "mkIf":
		return r.under(call, Choice{At: call.StartByte()})
	}
	at, ok := r.placeOf(call)
	if ok {
		at = r.wrapped(at, call, name)
	}
	return at, ok
}

// wrapped returns the place in a call of the function called name, which gives a
// priority or an order.
func (r *moduleReader) wrapped(at place, call syntax.Node, name string) place {
	switch name {
	case "mkBefore", "mkAfter", "mkOrder":
		at.ordered = true
		return at
	}
	p := priority{depth: len(at.path)}
	if len(at.path) > 0 && at.path[0] == "config" {
		p.depth--
	}
	if !at.ordered {
		p.number = r.priorityOf(call, name)
	}
	at.written = append(slices.Clip(at.written), p)
	return at
}

func (r *moduleReader) priorityOf(call syntax.Node, name string) int {
	function, _, _ := syntax.Application(call)
	if name != "mkOverride" {
		if !r.isLib(function, name) {
			return 0
		}
		return priorities[name]
	}
	function, number, ok := syntax.Application(syntax.Unwrap(function))
	if !ok || !r.isLib(function, name) {
		return 0
	}
	n, err := strconv.Atoi(syntax.Unwrap(number).Text())
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// isLib reports whether function is the one called name in lib.
func (r *moduleReader) isLib(function syntax.Node, name string) bool {
	path, ok := r.file.LibPath(function)
	return ok && len(path) > 0 && path[len(path)-1] == name
}

// libCall reports whether call gives args arguments to the function called name in lib.
func (r *moduleReader) libCall(call syntax.Node, name string, args int) bool {
	for range args {
		function, _, ok := syntax.Application(syntax.Unwrap(call))
		if !ok {
			return false
		}
		call = function
	}
	call = syntax.Unwrap(call)
	return calledName(call) == name && r.isLib(call, name)
}

// elements returns the place of what is in list.
func (r *moduleReader) elements(list syntax.Node) (place, bool) {
	n := list
	var when []Choice
	for range maxNested {
		parent := n.Parent()
		if _, argument, ok := syntax.Application(parent); ok {
			if argument != n {
				return place{}, false
			}
			switch name, _ := wrapperOf(parent, n); {
			case name == "mkMerge":
				at, ok := r.placeOf(parent)
				at.when = slices.Concat(at.when, when)
				return at, ok && len(at.when) <= maxChoices
			case r.libCall(parent, "optionals", 2):
				when = append(when, Choice{parent.StartByte(), Imported})
			default:
				return place{}, false
			}
			n = parent
			continue
		}
		switch parent.Kind() {
		case "parenthesized_expression":
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != n {
				return place{}, false
			}
		case "if_expression":
			side := sideOf(parent, n)
			if side == "" {
				return place{}, false
			}
			when = append(when, Choice{parent.StartByte(), side})
		case "binary_expression":
			if parent.ChildByFieldName("operator").Text() != "++" {
				return place{}, false
			}
		case "binding":
			if !isModuleList(parent) {
				return place{}, false
			}
			at, ok := r.listed(parent)
			at.when = slices.Concat(at.when, when)
			return at, ok && len(at.when) <= maxChoices
		default:
			return place{}, false
		}
		n = parent
	}
	return place{}, false
}

// isModuleList reports whether the binding has a list of modules.
func isModuleList(binding syntax.Node) bool {
	names := syntax.AttrPathOf(binding.ChildByFieldName("attrpath"))
	if len(names) == 0 {
		return false
	}
	switch name, _ := names[len(names)-1].Static(); name {
	case "imports", "modules", "sharedModules", "extraModules":
		return true
	}
	return false
}

// listed returns the module that the modules in the list of a binding become a part of.
func (r *moduleReader) listed(binding syntax.Node) (place, bool) {
	names, static := syntax.StaticPath(binding.ChildByFieldName("attrpath"))
	if static && names[len(names)-1] == "imports" {
		if at, ok := r.set(binding.Parent().Parent()); ok {
			path := slices.Concat(at.path, names[:len(names)-1])
			if len(path) == 0 {
				return place{module: at.module, when: at.when, top: true}, true
			}
			// Such as home-manager.users.me.
			return place{module: r.module(strconv.Itoa(at.module) + " " + strings.Join(path, "\x00")), when: at.when, top: true}, true
		}
	}
	return r.apart(binding), true
}

// apart returns the place of a module that belongs to nothing around it.
func (r *moduleReader) apart(binding syntax.Node) place {
	return place{module: r.module("at " + strconv.Itoa(binding.StartByte())), top: true}
}

func (r *moduleReader) module(key string) int {
	if r.modules == nil {
		return WholeFile + 1
	}
	n, ok := r.modules[key]
	if !ok {
		n = WholeFile + 1 + len(r.modules)
		r.modules[key] = n
	}
	return n
}

// moduleBinding returns the place of the value of a binding that holds a module, such as
// `nixosModules.a = ` or a machine of a NixOS test.
func (r *moduleReader) moduleBinding(binding syntax.Node) (place, bool) {
	names := syntax.AttrPathOf(binding.ChildByFieldName("attrpath"))
	if len(names) == 1 {
		outer := binding.Parent().Parent().Parent()
		for outer.Kind() == "parenthesized_expression" {
			outer = outer.Parent()
		}
		if outer.Kind() == "binding" {
			names = slices.Concat(syntax.AttrPathOf(outer.ChildByFieldName("attrpath")), names)
		}
	}
	if len(names) < 2 {
		return place{}, false
	}
	switch group, _ := names[len(names)-2].Static(); group {
	case "nixosModules", "darwinModules", "homeModules", "homeManagerModules", "flakeModules", "nodes":
		return r.apart(binding), true
	}
	return place{}, false
}

type having int

const (
	lacksIt having = iota
	hasIfTrue
	mayHaveIt
	hasIt
)

// has reports whether the set that expr gives has name.
func (r *moduleReader) has(expr syntax.Node, name string, deep int) having {
	if deep > maxNested {
		return mayHaveIt
	}
	expr = syntax.Unwrap(expr)
	if _, argument, ok := syntax.Application(expr); ok {
		if r.libCall(expr, "optionalAttrs", 2) {
			if r.has(argument, name, deep+1) == lacksIt {
				return lacksIt
			}
			return hasIfTrue
		}
		return mayHaveIt
	}
	switch expr.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		for _, entry := range expr.Entries() {
			names := syntax.AttrPathOf(entry.ChildByFieldName("attrpath"))
			if entry.Kind() != "binding" {
				names = syntax.AttrPathOf(entry.ChildByFieldName("attrs"))
			} else if len(names) > 0 {
				names = names[:1]
			}
			for _, n := range names {
				if text, ok := n.Static(); !ok {
					return mayHaveIt
				} else if text == name {
					return hasIt
				}
			}
		}
		return lacksIt
	case "if_expression":
		a, b := r.has(expr.ChildByFieldName("consequence"), name, deep+1), r.has(expr.ChildByFieldName("alternative"), name, deep+1)
		switch {
		case a == b:
			return a
		case a == mayHaveIt || b == mayHaveIt:
			return mayHaveIt
		}
		return hasIfTrue
	case "binary_expression":
		if expr.ChildByFieldName("operator").Text() == "//" {
			return max(r.has(expr.ChildByFieldName("left"), name, deep+1), r.has(expr.ChildByFieldName("right"), name, deep+1))
		}
	}
	return mayHaveIt
}

func wrapsAny(n syntax.Node) bool {
	n = syntax.Unwrap(n)
	_, argument, ok := syntax.Application(n)
	return ok && WrapsDefinition(n, argument)
}

// loads finds the files that expr takes modules or parts of config from.
func (r *moduleReader) loads(expr syntax.Node, at place, deep int, add func(Load)) {
	expr = syntax.Unwrap(expr)
	if deep > maxNested || len(at.when) > maxChoices || len(at.written) > 0 {
		return
	}
	if path, ok := r.loaded(expr); ok {
		l := Load{Module: at.module, Start: path.StartByte(), End: path.EndByte(), When: at.when}
		if path.Kind() == "path_expression" && !strings.Contains(path.Text(), "${") {
			l.Literal = path.Text()
		}
		add(l)
		return
	}
	if _, argument, ok := syntax.Application(expr); ok {
		name, wraps := wrapperOf(expr, argument)
		switch {
		case name == "mkMerge" && wraps:
			r.listLoads(argument, at, deep+1, add)
		case name == "mkIf" && wraps, r.libCall(expr, "optionalAttrs", 2):
			at.when = append(slices.Clip(at.when), Choice{At: expr.StartByte()})
			r.loads(argument, at, deep+1, add)
		}
		return
	}
	switch expr.Kind() {
	case "function_expression":
		if at.top {
			r.loads(expr.ChildByFieldName("body"), at, deep+1, add)
		}
	case "variable_expression":
		if value := r.local(expr); !value.IsZero() {
			r.loads(value, at, deep+1, add)
		}
	case "if_expression":
		r.sides(expr, at, func(n syntax.Node, at place) { r.loads(n, at, deep+1, add) })
	case "binary_expression":
		// What is on the left may lose names to the right.
		if expr.ChildByFieldName("operator").Text() == "//" && !wrapsAny(expr.ChildByFieldName("left")) {
			r.loads(expr.ChildByFieldName("right"), at, deep+1, add)
		}
	}
}

func (r *moduleReader) sides(choice syntax.Node, at place, visit func(syntax.Node, place)) {
	for _, side := range []syntax.Node{choice.ChildByFieldName("consequence"), choice.ChildByFieldName("alternative")} {
		under := at
		under.when = append(slices.Clip(at.when), Choice{choice.StartByte(), sideOf(choice, side)})
		visit(side, under)
	}
}

// listLoads is loads for a list.
func (r *moduleReader) listLoads(expr syntax.Node, at place, deep int, add func(Load)) {
	expr = syntax.Unwrap(expr)
	if deep > maxNested || len(at.when) > maxChoices {
		return
	}
	if function, argument, ok := syntax.Application(expr); ok {
		conditional := at
		conditional.when = append(slices.Clip(at.when), Choice{expr.StartByte(), Imported})
		switch {
		case r.libCall(expr, "optional", 2):
			r.loads(argument, conditional, deep+1, add)
		case r.libCall(expr, "optionals", 2):
			r.listLoads(argument, conditional, deep+1, add)
		default:
			mapper, f, ok := syntax.Application(syntax.Unwrap(function))
			if ok && calledName(syntax.Unwrap(mapper)) == "map" && r.importer(f) {
				r.listLoads(argument, at, deep+1, add)
			}
		}
		return
	}
	switch expr.Kind() {
	case "list_expression":
		for _, item := range expr.NamedChildren() {
			r.loads(item, at, deep+1, add)
		}
	case "variable_expression":
		if value := r.local(expr); !value.IsZero() {
			r.listLoads(value, at, deep+1, add)
		}
	case "if_expression":
		r.sides(expr, at, func(n syntax.Node, at place) { r.listLoads(n, at, deep+1, add) })
	case "binary_expression":
		if expr.ChildByFieldName("operator").Text() == "++" {
			r.listLoads(expr.ChildByFieldName("left"), at, deep+1, add)
			r.listLoads(expr.ChildByFieldName("right"), at, deep+1, add)
		}
	}
}

// local returns the value of a name that let or rec defines, or a zero node.
func (r *moduleReader) local(name syntax.Node) syntax.Node {
	ref := r.file.ReferenceAt(name.Range().Start)
	if ref == nil || ref.Target == nil || ref.Target.Dotted || ref.Target.Kind != LetBinding && ref.Target.Kind != RecAttr {
		return syntax.Node{}
	}
	return ref.Target.Value
}

// loaded returns the path of the file whose module expr is.
func (r *moduleReader) loaded(expr syntax.Node) (path syntax.Node, ok bool) {
	if isPath(expr) {
		return expr, true
	}
	for range maxNested {
		function, argument, ok := syntax.Application(expr)
		if !ok {
			return syntax.Node{}, false
		}
		if argument = syntax.Unwrap(argument); isPath(argument) && r.importer(function) {
			return argument, true
		}
		expr = syntax.Unwrap(function)
	}
	return syntax.Node{}, false
}

// isPath reports whether expr is a path of the workspace, or a sum that starts with one.
func isPath(expr syntax.Node) bool {
	for range maxNested {
		if expr.Kind() != "binary_expression" || expr.ChildByFieldName("operator").Text() != "+" {
			break
		}
		expr = syntax.Unwrap(expr.ChildByFieldName("left"))
	}
	return expr.Kind() == "path_expression"
}

// importer reports whether function is import, or one such as `file: import file args`.
func (r *moduleReader) importer(function syntax.Node) bool {
	function = syntax.Unwrap(function)
	if o := r.file.Origin(function); o.Kind == OriginGlobal {
		return o.Name == "import"
	}
	if function.Kind() == "variable_expression" {
		function = syntax.Unwrap(r.local(function))
	}
	parameter := function.ChildByFieldName("universal")
	if function.Kind() != "function_expression" || parameter.IsZero() || !function.ChildByFieldName("formals").IsZero() {
		return false
	}
	body := syntax.Unwrap(function.ChildByFieldName("body"))
	for range maxNested {
		inner, argument, ok := syntax.Application(body)
		if !ok {
			return false
		}
		if o := r.file.Origin(inner); o.Kind == OriginGlobal && o.Name == "import" {
			argument = syntax.Unwrap(argument)
			ref := r.file.ReferenceAt(argument.Range().Start)
			return argument.Kind() == "variable_expression" && ref != nil && ref.Target != nil &&
				ref.Target.Kind == Param && ref.Target.DefScope.Range == function.Range()
		}
		body = syntax.Unwrap(inner)
	}
	return false
}

// read adds what the value of a definition says to s.
func (r *moduleReader) read(value syntax.Node, at place, s *Setting) {
	for range maxNested {
		value = syntax.Unwrap(value)
		if value.Kind() == "variable_expression" {
			if local := r.local(value); !local.IsZero() {
				value = local
				continue
			}
		}
		_, argument, ok := syntax.Application(value)
		if !ok {
			break
		}
		name, wraps := wrapperOf(value, argument)
		if !wraps || name == "mkMerge" || !r.libCall(value, name, moduleWrappers[name]+1) {
			break
		}
		if name == "mkIf" {
			at.when = append(slices.Clip(at.when), Choice{At: value.StartByte()})
		} else {
			at = r.wrapped(at, value, name)
		}
		value = argument
	}
	s.When = at.when
	if len(value.Text()) <= maxValue && literal(value, 0) {
		s.Value = value.Text()
	}
	s.Group = value.Kind() == "attrset_expression" || value.Kind() == "rec_attrset_expression"
	if s.Group && len(value.Entries()) == 0 {
		s.Group = false
	}
	plain := r.plain(value, 0)
	switch direct := len(at.written) == 1 && at.written[0].depth == len(s.Loc); {
	case len(at.written) == 0 && plain:
		s.Priority, s.Depth = PlainPriority, len(s.Loc)
	case len(at.written) == 1 && (direct && !r.merged(value) || plain):
		s.Priority, s.Depth = at.written[0].number, at.written[0].depth
	}
}

func (r *moduleReader) merged(value syntax.Node) bool {
	_, argument, ok := syntax.Application(value)
	name, _ := wrapperOf(value, argument)
	return ok && name == "mkMerge"
}

// maxValue is the length of the longest value that Setting has.
const maxValue = 40

// literal reports whether the text of n is a value.
func literal(n syntax.Node, deep int) bool {
	switch n.Kind() {
	case "integer_expression", "float_expression", "uri_expression":
		return true
	case "string_expression", "path_expression":
		return !strings.Contains(n.Text(), "${") && !strings.Contains(n.Text(), "\n")
	case "variable_expression":
		return n.Text() == "true" || n.Text() == "false" || n.Text() == "null"
	case "unary_expression":
		return literal(n.ChildByFieldName("argument"), deep+1)
	case "attrset_expression":
		return len(n.NamedChildren()) == 0
	case "list_expression":
		return deep < 3 && !strings.Contains(n.Text(), "\n") && !slices.ContainsFunc(n.NamedChildren(), func(item syntax.Node) bool {
			return !literal(item, deep+1)
		})
	}
	return false
}

// plainFunctions of lib and builtins never return what mkForce and the like do.
var plainFunctions = map[string]bool{
	"attrNames": true, "attrValues": true, "boolToString": true, "concatLines": true, "concatLists": true, "concatMap": true,
	"concatMapAttrsStringSep": true, "concatMapStrings": true, "concatMapStringsSep": true, "concatStrings": true, "concatStringsSep": true,
	"elem": true, "escapeShellArg": true, "escapeShellArgs": true, "filter": true, "filterAttrs": true, "flatten": true,
	"genAttrs": true, "getExe": true, "getExe'": true, "hasAttr": true, "hasPrefix": true, "hasSuffix": true, "length": true,
	"listToAttrs": true, "makeBinPath": true, "makeLibraryPath": true, "makeSearchPath": true, "map": true, "mapAttrs": true,
	"mapAttrs'": true, "mapAttrsToList": true, "optional": true, "optionalAttrs": true, "optionalString": true, "optionals": true, "range": true,
	"readFile": true, "removePrefix": true, "removeSuffix": true, "replaceStrings": true, "splitString": true, "subtractLists": true,
	"toJSON": true, "toLower": true, "toString": true, "toUpper": true, "unique": true, "versionAtLeast": true, "versionOlder": true,
}

// plain reports whether n is a value without mkForce and the like. Those are sets, which
// most operators and functions do not return.
func (r *moduleReader) plain(n syntax.Node, deep int) bool {
	if deep > maxNested {
		return false
	}
	n = syntax.Unwrap(n)
	if function, _, ok := syntax.Application(n); ok {
		for {
			inner, _, ok := syntax.Application(syntax.Unwrap(function))
			if !ok {
				break
			}
			function = inner
		}
		if o := r.file.Origin(function); o.Kind == OriginGlobal {
			return plainFunctions[o.Name]
		}
		path, ok := r.file.LibPath(function)
		return ok && len(path) > 0 && plainFunctions[path[len(path)-1]]
	}
	switch n.Kind() {
	case "integer_expression", "float_expression", "uri_expression", "string_expression", "indented_string_expression", "path_expression",
		"hpath_expression", "spath_expression", "list_expression", "unary_expression", "has_attr_expression", "function_expression",
		"attrset_expression", "rec_attrset_expression":
		return true
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() == "//" {
			return r.plain(n.ChildByFieldName("left"), deep+1) && r.plain(n.ChildByFieldName("right"), deep+1)
		}
		return true
	case "if_expression":
		return r.plain(n.ChildByFieldName("consequence"), deep+1) && r.plain(n.ChildByFieldName("alternative"), deep+1)
	case "variable_expression":
		if literal(n, 0) {
			return true
		}
		if value := r.local(n); !value.IsZero() {
			return r.plain(value, deep+1)
		}
	case "select_expression":
		if !n.ChildByFieldName("default").IsZero() {
			return false
		}
	default:
		return false
	}
	switch o := r.file.Origin(n); o.Kind {
	case OriginConfig, OriginData:
		return true
	case OriginPackages:
		return len(o.Rest) > 0 && o.Rest[0] != "lib"
	}
	return false
}
