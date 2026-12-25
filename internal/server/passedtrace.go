package server

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedtrace.go evaluates the little of a file that says which paths it puts together:
// names from the list of a folder, filters on them, and the functions they go through. It
// never lists all values. It asks whether an expression can have one value, and the answer
// is no, yes, or not sure.

type verdict int

const (
	no verdict = iota
	unsure
	yes
)

func (v verdict) not() verdict { return yes - v }

func verdictOf(b bool) verdict {
	if b {
		return yes
	}
	return no
}

// traceFuel bounds the expressions that the question about one path may visit.
const traceFuel = 4000

// tracer reads one file.
type tracer struct {
	names  *scopes.File
	tree   *syntax.Tree
	folder string   // of the file, with slashes
	files  []string // the Nix files of the workspace, sorted
	target string   // the file that may be loaded, with slashes
	fuel   int
}

// given has what the parameters of the functions around an expression stand for.
type given map[*scopes.Binding]source

// source is where the value of a parameter comes from.
type source struct {
	kind sourceKind
	from syntax.Node     // the argument, or the list or set
	of   *scopes.Binding // for setValue, the parameter that has the name
	// text is the value, if it is known.
	text  string
	known bool
}

type sourceKind int

const (
	argumentSource sourceKind = iota
	elementOf
	nameOf
	setValue
)

func (g given) with(b *scopes.Binding, s source) given {
	if b == nil {
		return g
	}
	more := maps.Clone(g)
	if more == nil {
		more = given{}
	}
	more[b] = s
	return more
}

func (g given) knowing(b *scopes.Binding, text string) given {
	s := g[b]
	s.text, s.known = text, true
	return g.with(b, s)
}

// found has the ways in which an expression gets a value. Each says what the parameters
// are then.
type found struct {
	ways   []given
	unsure bool // there may be more
}

func (f found) verdict() verdict {
	switch {
	case len(f.ways) > 0:
		return yes
	case f.unsure:
		return unsure
	}
	return no
}

func (f *found) add(other found) {
	f.ways, f.unsure = append(f.ways, other.ways...), f.unsure || other.unsure
}

func foundIf(v verdict, g given) found {
	switch v {
	case yes:
		return found{ways: []given{g}}
	case unsure:
		return found{unsure: true}
	}
	return found{}
}

func (t *tracer) spent() bool {
	t.fuel--
	return t.fuel <= 0
}

// parameterAt returns the binding of the parameter that the name n stands for.
func (t *tracer) parameterAt(n syntax.Node) *scopes.Binding {
	if n.Kind() != "variable_expression" {
		return nil
	}
	r := t.names.ReferenceAt(n.Range().Start)
	if r == nil || r.Target == nil || r.Target.Kind != scopes.Param {
		return nil
	}
	return r.Target
}

// value follows a name to the expression that it stands for. ok is false if n is no name,
// or the value is not known as an expression.
func (t *tracer) value(n syntax.Node, g given) (syntax.Node, bool) {
	if b := t.parameterAt(n); b != nil {
		s, known := g[b]
		return s.from, known && s.kind == argumentSource && !s.from.IsZero()
	}
	value := localValue(t.names, n)
	return value, value != n
}

// function returns the parameters of the function that n is, in order, with nil for a set
// of formals, and its body.
func (t *tracer) function(n syntax.Node) (parameters []*scopes.Binding, body syntax.Node, ok bool) {
	for n = syntax.Unwrap(n); n.Kind() == "function_expression"; n = syntax.Unwrap(body) {
		parameters = append(parameters, t.parameterOf(n))
		body = n.ChildByFieldName("body")
	}
	return parameters, body, len(parameters) > 0
}

func (t *tracer) parameterOf(function syntax.Node) *scopes.Binding {
	at := function.Range()
	for _, s := range t.names.Scopes {
		if s.Kind == scopes.ScopeFunction && s.Range == at && len(s.Bindings) == 1 && s.Bindings[0].Kind == scopes.Param {
			return s.Bindings[0]
		}
	}
	return nil
}

// libraryName returns the name of the function of builtins or lib that n is.
func (t *tracer) libraryName(n syntax.Node) string {
	if o := t.names.Origin(n); o.Kind == scopes.OriginGlobal {
		return o.Name
	}
	if path, ok := t.names.LibPath(n); ok && len(path) > 0 {
		return path[len(path)-1]
	}
	return ""
}

// call splits `f a b` into the function and its arguments. The function has a name if it
// is one of builtins or lib. Otherwise it may be a function of the file.
func (t *tracer) call(n syntax.Node, g given) (head syntax.Node, name string, arguments []syntax.Node) {
	for !t.spent() {
		n = syntax.Unwrap(n)
		if function, argument, ok := syntax.Application(n); ok {
			arguments = append(arguments, argument)
			n = function
			continue
		}
		if name = t.libraryName(n); name != "" {
			break
		}
		value, ok := t.value(n, g)
		if !ok {
			break
		}
		n = value
	}
	slices.Reverse(arguments)
	return n, name, arguments
}

// applied returns g with the arguments of a call of the function head, and the body that
// the call has as its value. It fails for too few arguments, and for a function that is
// already running.
func (t *tracer) applied(head syntax.Node, arguments []source, g given) (body syntax.Node, inside given, ok bool) {
	parameters, body, ok := t.function(head)
	if !ok || len(parameters) != len(arguments) {
		return body, nil, false
	}
	for i, b := range parameters {
		if _, running := g[b]; b != nil && running {
			return body, nil, false
		}
		g = g.with(b, arguments[i])
	}
	return body, g, true
}

func asSources(arguments []syntax.Node) []source {
	sources := make([]source, len(arguments))
	for i, n := range arguments {
		sources[i].from = n
	}
	return sources
}

// piece is a part of a string or path: text, or an expression that is not known.
type piece struct {
	text string
	hole syntax.Node
}

// pieces reads a string or a path. A path literal gives an absolute path.
func (t *tracer) pieces(n syntax.Node, g given) []piece {
	n = syntax.Unwrap(n)
	hole := []piece{{hole: n}}
	if t.spent() {
		return hole
	}
	if selected, ok := syntax.AsSelectExpr(n); ok {
		// local.${name}, where local lists a folder
		path := selected.ChildByFieldName("attrpath").NamedChildren()
		if len(path) != 1 || !selected.ChildByFieldName("default").IsZero() {
			return hole
		}
		name, ok := syntax.StaticName(path[0])
		if !ok && path[0].Kind() == "interpolation" {
			name, ok = t.text(path[0].ChildByFieldName("expression"), g)
		} else if !ok {
			name, ok = t.text(path[0], g)
		}
		if kind, known := t.typeIn(selected.ChildByFieldName("expression"), name, g); ok && known {
			return []piece{{text: kind}}
		}
		return hole
	}
	switch n.Kind() {
	case "string_expression", "indented_string_expression":
		texts, holes, ok := syntax.StringParts(n)
		if !ok {
			return hole
		}
		parts := []piece{{text: texts[0]}}
		for i, inner := range holes {
			parts = join(parts, t.pieces(inner.ChildByFieldName("expression"), g))
			parts = join(parts, []piece{{text: texts[i+1]}})
		}
		return parts
	case "path_expression":
		return t.pathPieces(n, g)
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() == "+" {
			return join(t.pieces(n.ChildByFieldName("left"), g), t.pieces(n.ChildByFieldName("right"), g))
		}
	case "variable_expression":
		if b := t.parameterAt(n); b != nil {
			switch s := g[b]; {
			case s.known:
				return []piece{{text: s.text}}
			case s.kind == setValue:
				if name, ok := g[s.of]; ok && name.known {
					if kind, ok := t.typeIn(s.from, name.text, g); ok {
						return []piece{{text: kind}}
					}
				}
			}
		}
		if value, ok := t.value(n, g); ok {
			return t.pieces(value, g)
		}
	case "apply_expression":
		head, name, arguments := t.call(n, g)
		switch {
		case name == "toString" && len(arguments) == 1:
			return t.pieces(arguments[0], g)
		case (name == "removeSuffix" || name == "removePrefix" || name == "baseNameOf") && len(arguments) > 0:
			of, ok := t.text(arguments[len(arguments)-1], g)
			if !ok {
				return hole
			}
			if name == "baseNameOf" && len(arguments) == 1 {
				return []piece{{text: path.Base(of)}}
			}
			affix, ok := t.text(arguments[0], g)
			switch {
			case !ok || len(arguments) != 2:
				return hole
			case name == "removeSuffix":
				return []piece{{text: strings.TrimSuffix(of, affix)}}
			}
			return []piece{{text: strings.TrimPrefix(of, affix)}}
		case name == "":
			if body, inside, ok := t.applied(head, asSources(arguments), g); ok {
				if text, ok := t.text(body, inside); ok {
					return []piece{{text: text}}
				}
			}
		}
	}
	return hole
}

func (t *tracer) pathPieces(n syntax.Node, g given) []piece {
	hole := []piece{{hole: n}}
	text := n.Text()
	if strings.HasPrefix(text, "~") || strings.HasPrefix(text, "<") || n.HasError() {
		return hole
	}
	absolute := func(literal string) string {
		to := literal
		if !path.IsAbs(to) {
			to = path.Join(t.folder, to)
		}
		if strings.HasSuffix(literal, "/") && to != "/" {
			to += "/"
		}
		return to
	}
	var parts []piece
	at := 0
	for _, inner := range n.NamedChildren() {
		if inner.Kind() != "interpolation" {
			continue
		}
		before := text[at : inner.StartByte()-n.StartByte()]
		if at == 0 {
			before = absolute(before)
		}
		parts = join(parts, []piece{{text: before}})
		parts = join(parts, t.pieces(inner.ChildByFieldName("expression"), g))
		at = inner.EndByte() - n.StartByte()
	}
	if at == 0 {
		return []piece{{text: absolute(text)}}
	}
	return join(parts, []piece{{text: text[at:]}})
}

// join puts b after a, with one text between two holes.
func join(a, b []piece) []piece {
	a = slices.Clip(a)
	for _, p := range b {
		if last := len(a) - 1; p.hole.IsZero() && last >= 0 && a[last].hole.IsZero() {
			a[last].text += p.text
			continue
		}
		a = append(a, p)
	}
	return a
}

// text returns the value of a string or path that is known.
func (t *tracer) text(n syntax.Node, g given) (string, bool) {
	parts := t.pieces(n, g)
	if len(parts) != 1 || !parts[0].hole.IsZero() {
		return "", false
	}
	return parts[0].text, true
}

// match finds the ways in which n is want.
func (t *tracer) match(n syntax.Node, want string, g given) found {
	if t.spent() {
		return found{unsure: true}
	}
	parts := t.pieces(n, g)
	if len(parts) > 0 && parts[0].hole.IsZero() && strings.HasPrefix(parts[0].text, "/") {
		// Nix cleans a path, as in `./. + "/../lib/${name}"`.
		if text := path.Clean(parts[0].text); len(parts) > 1 && strings.HasSuffix(parts[0].text, "/") && text != "/" {
			parts[0].text = text + "/"
		} else {
			parts[0].text = text
		}
	}
	var holes []syntax.Node
	middle := "" // after the first hole
	rest := want
	for i, p := range parts {
		switch {
		case !p.hole.IsZero():
			holes = append(holes, p.hole)
		case i == 0:
			var ok bool
			if rest, ok = strings.CutPrefix(rest, p.text); !ok {
				return found{}
			}
			if len(parts) == 1 {
				return foundIf(verdictOf(rest == ""), g)
			}
		case i == len(parts)-1:
			var ok bool
			if rest, ok = strings.CutSuffix(rest, p.text); !ok {
				return found{}
			}
		case len(holes) == 1:
			middle = p.text
		}
	}
	if len(holes) == 1 {
		return t.is(holes[0], rest, g)
	}
	if len(holes) == 0 {
		return found{unsure: true}
	}
	for _, hole := range holes {
		// The first argument of `folder: map (name: folder + "/${name}")`.
		b := t.parameterAt(hole)
		if _, known := g[b]; b == nil || known {
			continue
		}
		ways, ok := t.sites(b, g)
		all := found{unsure: !ok}
		for _, way := range ways {
			all.add(t.match(n, want, way))
		}
		return all
	}
	// ./${folder}/${name}
	b := t.parameterAt(holes[0])
	if first, _, ok := strings.Cut(rest, "/"); ok && b != nil && strings.HasPrefix(middle, "/") {
		if in := t.is(holes[0], first, g); in.verdict() == yes && !in.unsure {
			var all found
			for _, way := range in.ways {
				all.add(t.match(n, want, way))
			}
			return all
		}
	}
	return found{unsure: true}
}

// is finds the ways in which the expression n, which is not known, is want.
func (t *tracer) is(n syntax.Node, want string, g given) found {
	n = syntax.Unwrap(n)
	if t.spent() {
		return found{unsure: true}
	}
	if b := t.parameterAt(n); b != nil {
		if s, known := g[b]; known {
			return t.fromSource(b, s, want, g)
		}
		ways, ok := t.sites(b, g)
		all := found{unsure: !ok}
		for _, way := range ways {
			all.add(t.fromSource(b, way[b], want, way))
		}
		return all
	}
	switch n.Kind() {
	case "if_expression":
		a, b := t.match(n.ChildByFieldName("consequence"), want, g), t.match(n.ChildByFieldName("alternative"), want, g)
		switch t.truth(n.ChildByFieldName("condition"), g) {
		case yes:
			return a
		case no:
			return b
		}
		if a.verdict() == no && b.verdict() == no {
			return found{}
		}
	case "apply_expression":
		_, name, arguments := t.call(n, g)
		if len(arguments) != 2 || name != "removeSuffix" && name != "removePrefix" {
			break
		}
		affix, ok := t.text(arguments[0], g)
		if !ok || affix == "" {
			break
		}
		with, has := want+affix, strings.HasSuffix(want, affix)
		if name == "removePrefix" {
			with, has = affix+want, strings.HasPrefix(want, affix)
		}
		all := t.match(arguments[1], with, g)
		if !has {
			all.add(t.match(arguments[1], want, g))
		}
		return all
	}
	return found{unsure: true}
}

// fromSource finds the ways in which the parameter b, which has the source s, is want.
func (t *tracer) fromSource(b *scopes.Binding, s source, want string, g given) found {
	switch {
	case s.known:
		return foundIf(verdictOf(s.text == want), g)
	case s.kind == argumentSource && !s.from.IsZero():
		all := t.match(s.from, want, g)
		for i, way := range all.ways {
			all.ways[i] = way.with(b, s).knowing(b, want)
		}
		return all
	case s.kind == elementOf:
		return foundIf(t.inList(s.from, want, g), g.knowing(b, want))
	case s.kind == nameOf:
		return foundIf(t.inSet(s.from, want, g), g.knowing(b, want))
	}
	return found{unsure: true}
}

// sites returns what the parameters around b are at each place that calls their function.
// It is not ok if something else may call it.
func (t *tracer) sites(b *scopes.Binding, g given) (ways []given, ok bool) {
	at := b.DefScope.Range
	function := t.tree.ExpressionSpanning(t.tree.OffsetAt(at.Start), t.tree.OffsetAt(at.End))
	if function.Kind() != "function_expression" {
		return nil, false
	}
	// In `a: b: body` the function that has a is around the one that has b.
	for outer := outOfParens(function).Parent(); outer.Kind() == "function_expression"; outer = outOfParens(function).Parent() {
		function = outer
	}
	parameters, _, _ := t.function(function)
	whole := outOfParens(function)
	if whole.Parent().Parent().IsZero() {
		return nil, false // the value of the file
	}
	uses := []syntax.Node{whole}
	if b, named := t.names.NamedUses(t.tree, whole); b != nil {
		if b.Kind != scopes.LetBinding || len(b.Var.Defs) != 1 {
			return nil, false
		}
		uses = named
	}
	for _, use := range uses {
		if t.spent() {
			return nil, false
		}
		sources, ok := t.sourcesAt(outOfParens(use), parameters, g)
		if !ok {
			return nil, false
		}
		way := g
		for i, p := range parameters[:min(len(parameters), len(sources))] {
			if _, running := g[p]; p != nil && running {
				return nil, false
			}
			way = way.with(p, sources[i])
		}
		if _, has := way[b]; !has {
			return nil, false
		}
		ways = append(ways, way)
	}
	return ways, true
}

// sourcesAt returns what the function use gets where it is used: the arguments of a call,
// or what a function such as map gives it.
func (t *tracer) sourcesAt(use syntax.Node, parameters []*scopes.Binding, g given) ([]source, bool) {
	arguments := argumentsAfter(use)
	sources := asSources(arguments)
	if len(sources) >= len(parameters) {
		return sources, true
	}
	for range arguments {
		use = outOfParens(use).Parent()
	}
	use = outOfParens(use)
	mapper, argument, ok := syntax.Application(use.Parent())
	if !ok || argument != use {
		return nil, false
	}
	_, name, before := t.call(mapper, g)
	all := slices.Concat(before, []syntax.Node{use}, argumentsAfter(use.Parent()))
	at := len(before)
	if name == "flip" && len(all) == 3 && at == 2 { // flip map list function
		name = t.libraryName(all[0])
		all, at = []syntax.Node{all[2], all[1]}, 0
	}
	first := len(sources) // the parameter that gets the first value
	named := func(set syntax.Node) []source {
		var name *scopes.Binding
		if first < len(parameters) {
			name = parameters[first]
		}
		return append(sources, source{kind: nameOf, from: set}, source{kind: setValue, from: set, of: name})
	}
	switch {
	case len(all) == 2 && at == 0:
		switch name {
		case "map", "concatMap", "filter", "any", "all", "partition":
			return append(sources, source{kind: elementOf, from: all[1]}), true
		case "imap0", "imap1":
			return append(sources, source{}, source{kind: elementOf, from: all[1]}), true
		case "mapAttrs", "mapAttrs'", "mapAttrsToList", "concatMapAttrs", "filterAttrs":
			return named(all[1]), true
		}
	case len(all) == 2 && at == 1 && (name == "forEach" || name == "genAttrs"):
		return append(sources, source{kind: elementOf, from: all[0]}), true
	case len(all) == 3 && at == 0:
		switch name {
		case "foldl'", "foldl":
			return append(sources, source{}, source{kind: elementOf, from: all[2]}), true
		case "foldr", "fold":
			return append(sources, source{kind: elementOf, from: all[2]}, source{}), true
		}
	}
	return nil, false
}

// inList reports whether the list n has the string or path want.
func (t *tracer) inList(n syntax.Node, want string, g given) verdict {
	n = syntax.Unwrap(n)
	if t.spent() {
		return unsure
	}
	if selected, ok := syntax.AsSelectExpr(n); ok {
		// (lib.partition test list).right
		path, _ := syntax.StaticPath(selected.ChildByFieldName("attrpath"))
		_, name, arguments := t.call(selected.ChildByFieldName("expression"), g)
		if name != "partition" || len(arguments) != 2 || len(path) != 1 {
			return unsure
		}
		passes := t.holds(arguments[0], g, source{text: want, known: true})
		switch path[0] {
		case "right":
		case "wrong":
			passes = passes.not()
		default:
			return unsure
		}
		return min(t.inList(arguments[1], want, g), passes)
	}
	switch n.Kind() {
	case "list_expression":
		in := no
		for _, element := range n.NamedChildren() {
			if element.Kind() != "comment" {
				in = max(in, t.match(element, want, g).verdict())
			}
		}
		return in
	case "variable_expression":
		if value, ok := t.value(n, g); ok {
			return t.inList(value, want, g)
		}
		return unsure
	case "if_expression":
		return t.either(n, g, func(branch syntax.Node) verdict { return t.inList(branch, want, g) })
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() == "++" {
			return max(t.inList(n.ChildByFieldName("left"), want, g), t.inList(n.ChildByFieldName("right"), want, g))
		}
	}
	head, name, arguments := t.call(n, g)
	count := len(arguments)
	switch {
	case count == 0:
	case name == "":
		if body, inside, ok := t.applied(head, asSources(arguments), g); ok {
			return t.inList(body, want, inside)
		}
	case count == 1:
		switch name {
		case "attrNames":
			return t.inSet(arguments[0], want, g)
		case "naturalSort", "unique", "reverseList":
			return t.inList(arguments[0], want, g)
		}
	case count == 2:
		switch name {
		case "filter":
			return min(t.inList(arguments[1], want, g), t.holds(arguments[0], g, source{text: want, known: true}))
		case "sort", "sortOn":
			return t.inList(arguments[1], want, g)
		case "subtractLists":
			return min(t.inList(arguments[1], want, g), t.inList(arguments[0], want, g).not())
		case "remove":
			return min(t.inList(arguments[1], want, g), t.match(arguments[0], want, g).verdict().not())
		case "optionals":
			return min(t.inList(arguments[1], want, g), t.truth(arguments[0], g))
		case "optional":
			return min(t.match(arguments[1], want, g).verdict(), t.truth(arguments[0], g))
		case "map", "mapAttrsToList":
			return t.mapped(arguments[0], want, g, name == "map", arguments[1])
		case "forEach":
			return t.mapped(arguments[1], want, g, true, arguments[0])
		}
	}
	return unsure
}

// mapped reports whether function gives want for something in of, a list or a set.
func (t *tracer) mapped(function syntax.Node, want string, g given, list bool, of syntax.Node) verdict {
	head, name, before := t.call(function, g)
	if list && len(before) == 1 && (name == "removeSuffix" || name == "removePrefix") {
		affix, ok := t.text(before[0], g)
		if !ok || affix == "" {
			return unsure
		}
		with, has := want+affix, strings.HasSuffix(want, affix)
		if name == "removePrefix" {
			with, has = affix+want, strings.HasPrefix(want, affix)
		}
		in := t.inList(of, with, g)
		if !has {
			in = max(in, t.inList(of, want, g))
		}
		return in
	}
	parameters, _, ok := t.function(head)
	if !ok || name != "" {
		return unsure
	}
	sources := asSources(before)
	if list {
		sources = append(sources, source{kind: elementOf, from: of})
	} else {
		var b *scopes.Binding
		if len(before) < len(parameters) {
			b = parameters[len(before)]
		}
		sources = append(sources, source{kind: nameOf, from: of}, source{kind: setValue, from: of, of: b})
	}
	body, inside, ok := t.applied(head, sources, g)
	if !ok {
		return unsure
	}
	return t.match(body, want, inside).verdict()
}

// either reads an if.
func (t *tracer) either(n syntax.Node, g given, in func(syntax.Node) verdict) verdict {
	condition := t.truth(n.ChildByFieldName("condition"), g)
	a, b := unsure, unsure
	if condition != no {
		a = in(n.ChildByFieldName("consequence"))
	}
	if condition != yes {
		b = in(n.ChildByFieldName("alternative"))
	}
	switch {
	case condition == yes || condition == unsure && a == b:
		return a
	case condition == no:
		return b
	}
	return unsure
}

// inSet reports whether the set n has an attribute called want.
func (t *tracer) inSet(n syntax.Node, want string, g given) verdict {
	n = syntax.Unwrap(n)
	if t.spent() {
		return unsure
	}
	switch n.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		names, all := t.names.ArgumentNames(n)
		switch {
		case slices.Contains(names, want):
			return yes
		case all:
			return no
		}
		return unsure
	case "variable_expression":
		if value, ok := t.value(n, g); ok {
			return t.inSet(value, want, g)
		}
		return unsure
	case "if_expression":
		return t.either(n, g, func(branch syntax.Node) verdict { return t.inSet(branch, want, g) })
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() == "//" {
			return max(t.inSet(n.ChildByFieldName("left"), want, g), t.inSet(n.ChildByFieldName("right"), want, g))
		}
	}
	head, name, arguments := t.call(n, g)
	switch {
	case len(arguments) == 0:
	case name == "":
		if body, inside, ok := t.applied(head, asSources(arguments), g); ok {
			return t.inSet(body, want, inside)
		}
	case name == "readDir" && len(arguments) == 1:
		if folder, ok := t.text(arguments[0], g); ok {
			_, in := t.entry(folder, want)
			return in
		}
	case len(arguments) != 2:
	case name == "filterAttrs":
		passes := t.holds(arguments[0], g, source{text: want, known: true}, source{kind: setValue, from: arguments[1]})
		return min(t.inSet(arguments[1], want, g), passes)
	case name == "mapAttrs":
		return t.inSet(arguments[1], want, g)
	case name == "genAttrs":
		return t.inList(arguments[0], want, g)
	case name == "removeAttrs":
		return min(t.inSet(arguments[0], want, g), t.inList(arguments[1], want, g).not())
	case name == "optionalAttrs":
		return min(t.inSet(arguments[1], want, g), t.truth(arguments[0], g))
	}
	return unsure
}

// typeIn returns the type of the entry called name in the set n, if that has the types
// that readDir gives.
func (t *tracer) typeIn(n syntax.Node, name string, g given) (kind string, ok bool) {
	n = syntax.Unwrap(n)
	if t.spent() {
		return "", false
	}
	if value, ok := t.value(n, g); ok {
		return t.typeIn(value, name, g)
	}
	head, function, arguments := t.call(n, g)
	switch {
	case function == "readDir" && len(arguments) == 1:
		if folder, ok := t.text(arguments[0], g); ok {
			kind, in := t.entry(folder, name)
			return kind, in == yes
		}
	case function == "filterAttrs" && len(arguments) == 2:
		return t.typeIn(arguments[1], name, g)
	case function == "removeAttrs" && len(arguments) == 2:
		return t.typeIn(arguments[0], name, g)
	case function == "":
		if body, inside, ok := t.applied(head, asSources(arguments), g); ok && len(arguments) > 0 {
			return t.typeIn(body, name, inside)
		}
	}
	return "", false
}

// entry returns the type of what is called name in folder. The server only knows the Nix
// files, so it is not sure about any other name.
func (t *tracer) entry(folder, name string) (kind string, in verdict) {
	if name == "" || strings.Contains(name, "/") || !path.IsAbs(folder) && !filepath.IsAbs(filepath.FromSlash(folder)) {
		return "", no
	}
	at := path.Join(folder, name)
	kind = "regular"
	if at != t.target && !t.isFile(at) {
		kind = "directory"
		below := filepath.FromSlash(at) + string(filepath.Separator)
		i := sort.SearchStrings(t.files, below)
		if !strings.HasPrefix(t.target, at+"/") && (i == len(t.files) || !strings.HasPrefix(t.files[i], below)) {
			return "", unsure
		}
	}
	if info, err := os.Lstat(filepath.FromSlash(at)); err == nil && info.Mode()&os.ModeSymlink != 0 {
		kind = "symlink"
	}
	return kind, yes
}

func (t *tracer) isFile(at string) bool {
	_, ok := slices.BinarySearch(t.files, filepath.FromSlash(at))
	return ok
}

// holds reports whether test is true for the arguments.
func (t *tracer) holds(test syntax.Node, g given, arguments ...source) verdict {
	head, name, before := t.call(test, g)
	if name == "" {
		parameters, _, _ := t.function(head)
		if last := len(arguments) - 1; arguments[last].kind == setValue && len(before) < len(parameters) {
			// The type belongs to the name, which may have no parameter that is used.
			kind, ok := t.typeIn(arguments[last].from, arguments[0].text, g)
			arguments = slices.Clone(arguments)
			arguments[last] = source{text: kind, known: ok}
		}
		body, inside, ok := t.applied(head, append(asSources(before), arguments...), g)
		if !ok {
			return unsure
		}
		return t.truth(body, inside)
	}
	texts := make([]string, 0, 2)
	for _, n := range before {
		text, ok := t.text(n, g)
		if !ok {
			break
		}
		texts = append(texts, text)
	}
	if len(texts) == len(before) && len(arguments) == 1 && len(texts) == 1 {
		return stringTest(name, texts[0], arguments[0].text)
	}
	return unsure
}

// stringTest applies a function of lib that compares two strings.
func stringTest(name, a, b string) verdict {
	switch name {
	case "hasSuffix":
		return verdictOf(strings.HasSuffix(b, a))
	case "hasPrefix":
		return verdictOf(strings.HasPrefix(b, a))
	case "hasInfix":
		return verdictOf(strings.Contains(b, a))
	}
	return unsure
}

// truth evaluates a condition.
func (t *tracer) truth(n syntax.Node, g given) verdict {
	n = syntax.Unwrap(n)
	if t.spent() {
		return unsure
	}
	switch n.Kind() {
	case "variable_expression":
		switch t.libraryName(n) {
		case "true":
			return yes
		case "false":
			return no
		}
		if value, ok := t.value(n, g); ok {
			return t.truth(value, g)
		}
		return unsure
	case "unary_expression":
		if n.ChildByFieldName("operator").Text() == "!" {
			return t.truth(n.ChildByFieldName("argument"), g).not()
		}
		return unsure
	case "if_expression":
		return t.either(n, g, func(branch syntax.Node) verdict { return t.truth(branch, g) })
	case "binary_expression":
		left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		switch operator := n.ChildByFieldName("operator").Text(); operator {
		case "&&":
			return min(t.truth(left, g), t.truth(right, g))
		case "||":
			return max(t.truth(left, g), t.truth(right, g))
		case "->":
			return max(t.truth(left, g).not(), t.truth(right, g))
		case "==", "!=":
			a, known := t.text(left, g)
			b, both := t.text(right, g)
			if !known || !both {
				return unsure
			}
			return verdictOf((a == b) == (operator == "=="))
		}
	}
	head, name, arguments := t.call(n, g)
	switch {
	case len(arguments) == 0:
	case name == "":
		if body, inside, ok := t.applied(head, asSources(arguments), g); ok {
			return t.truth(body, inside)
		}
	case name == "pathExists" && len(arguments) == 1:
		if at, ok := t.text(arguments[0], g); ok && (path.Clean(at) == t.target || t.isFile(path.Clean(at))) {
			return yes
		}
	case name == "elem" && len(arguments) == 2:
		if text, ok := t.text(arguments[0], g); ok {
			return t.inList(arguments[1], text, g)
		}
	case (name == "any" || name == "all") && len(arguments) == 2:
		return t.quantified(name == "any", arguments[0], arguments[1], g)
	case len(arguments) == 2:
		a, known := t.text(arguments[0], g)
		b, both := t.text(arguments[1], g)
		if known && both {
			return stringTest(name, a, b)
		}
	}
	return unsure
}

// quantified evaluates `any test list` and `all test list` for a list that is spelled out.
func (t *tracer) quantified(anyOf bool, test, list syntax.Node, g given) verdict {
	list = syntax.Unwrap(list)
	if value, ok := t.value(list, g); ok {
		list = syntax.Unwrap(value)
	}
	if list.Kind() != "list_expression" {
		return unsure
	}
	result := verdictOf(!anyOf)
	for _, element := range list.NamedChildren() {
		if element.Kind() == "comment" {
			continue
		}
		one := unsure
		if text, ok := t.text(element, g); ok {
			one = t.holds(test, g, source{text: text, known: true})
		}
		if anyOf {
			result = max(result, one)
		} else {
			result = min(result, one)
		}
	}
	return result
}

// staticPath returns where the path literal n leads, with slashes.
func (t *tracer) staticPath(n syntax.Node) (string, bool) {
	if n.Kind() != "path_expression" {
		return "", false
	}
	ref, static := imports.RefOf(n)
	if !static {
		return "", false
	}
	return scopes.AbsolutePath(filepath.FromSlash(t.folder), ref.Literal), true
}
