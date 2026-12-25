package server

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedlisting.go finds the calls of a file by a path that the code puts together, as in
// `map (name: import (./. + "/${name}") args) (attrNames (readDir ./.))`. passedtrace.go
// says which paths those are.

func (s *passedSearch) tracer(in *callerFile, names *scopes.File, tree *syntax.Tree, target string) *tracer {
	return &tracer{
		names: names, tree: tree, files: s.doc.state.Files, fuel: traceFuel,
		folder: filepath.ToSlash(filepath.Dir(in.path)), target: filepath.ToSlash(target),
	}
}

// loaded is a call that a path leads to.
type loaded struct {
	call
	whole syntax.Node // the call with all its arguments
}

// builtCalls returns the calls of the target by the paths that are put together at the
// offsets in at, and by those that start with the folder it is in, if the file lists that.
// It is not ok if another one may load it.
func (t *tracer) builtCalls(at []int, listed listing) (calls []call, ok bool) {
	if listed == treeListed {
		return nil, false
	}
	paths := make([]syntax.Node, 0, len(at))
	add := func(n syntax.Node) {
		if n = wholeSum(n); !slices.Contains(paths, n) {
			paths = append(paths, n)
		}
	}
	if listed == folderListed {
		from, ok := t.pathsFrom(filepath.ToSlash(listedIn(filepath.FromSlash(t.target))))
		if !ok {
			return nil, false
		}
		for _, n := range from {
			add(n)
		}
	}
	for _, offset := range at {
		n, ok := t.pathAt(offset)
		if !ok {
			return nil, false
		}
		add(n)
	}
	for _, n := range paths {
		found, ok := t.callsBy(n)
		if !ok {
			return nil, false
		}
		calls = append(calls, found...)
	}
	return calls, true
}

// pathAt returns the string or path that starts at offset.
func (t *tracer) pathAt(offset int) (n syntax.Node, ok bool) {
	t.tree.WalkNear(offset, offset, func(inner syntax.Node) bool {
		switch inner.Kind() {
		case "string_expression", "indented_string_expression", "path_expression":
			if inner.StartByte() == offset {
				n = inner
			}
		}
		return n.IsZero()
	})
	return n, !n.IsZero()
}

// wholeSum returns the sum that n is a part of.
func wholeSum(n syntax.Node) syntax.Node {
	for {
		outer := outOfParens(n).Parent()
		if outer.Kind() != "binary_expression" || outer.ChildByFieldName("operator").Text() != "+" {
			return n
		}
		n = outer
	}
}

// targets returns the paths that load the target: a folder stands for its default.nix.
func (t *tracer) targets() []string {
	if path.Base(t.target) == "default.nix" {
		return []string{t.target, path.Dir(t.target)}
	}
	return []string{t.target}
}

// callsBy returns the calls that load the target by the path n.
func (t *tracer) callsBy(n syntax.Node) (calls []call, ok bool) {
	if readAsText(t.names, n) {
		return nil, true
	}
	for _, target := range t.targets() {
		t.fuel = traceFuel
		found := t.match(n, target, nil)
		if found.verdict() == no {
			continue
		}
		if found.unsure {
			// It may still be clear that nothing loads it.
			some, ok := t.follow(n, target, nil, 0)
			if (!ok || len(some) > 0) && !t.leadsElsewhere(n) {
				return nil, false
			}
			continue
		}
		for _, way := range found.ways {
			some, ok := t.follow(n, target, way, 0)
			if !ok || t.fuel <= 0 {
				return nil, false
			}
			for _, l := range some {
				if !slices.ContainsFunc(calls, func(c call) bool { return c.packaged == l.packaged && slices.Equal(c.arguments, l.arguments) }) {
					calls = append(calls, l.call)
				}
			}
		}
	}
	return calls, true
}

// leadsElsewhere reports whether n ends with a string whose names are all known, so that
// it is clear without the start of the path.
func (t *tracer) leadsElsewhere(n syntax.Node) bool {
	for n.Kind() == "binary_expression" {
		n = syntax.Unwrap(n.ChildByFieldName("right"))
	}
	return buildsOther(t.names, t.tree, n, t.targets())
}

// maxFollowed is how many names and functions a path may go through.
const maxFollowed = 8

// follow finds the calls that load the path n, which is value. It fails if n may go to
// something that loads it in another way.
func (t *tracer) follow(n syntax.Node, value string, g given, depth int) (calls []loaded, ok bool) {
	if depth > maxFollowed || t.spent() {
		return nil, false
	}
	n = outOfBody(n)
	parent := n.Parent()
	if function, argument, ok := syntax.Application(parent); ok {
		if argument != n {
			return nil, false
		}
		if takesSources(t.names, function) {
			return nil, true
		}
		return t.followCall(n, parent, function, value, g, depth)
	}
	each := func(uses []syntax.Node) (calls []loaded, ok bool) {
		for _, use := range uses {
			more, ok := t.follow(use, value, g, depth+1)
			if !ok {
				return nil, false
			}
			calls = append(calls, more...)
		}
		return calls, true
	}
	if uses, ok := t.usesOfLet(n); ok {
		return each(uses)
	}
	switch parent.Kind() {
	case "binary_expression":
		switch parent.ChildByFieldName("operator").Text() {
		case "==", "!=":
			return nil, true
		case "+":
			// A longer path is another one, which pathMentions has.
			right := parent.ChildByFieldName("right")
			text, static := syntax.StaticName(syntax.Unwrap(right))
			return nil, right != n && (static && strings.HasPrefix(text, "/") || value == t.target)
		}
	case "interpolation":
		text := parent.Parent()
		texts, _, ok := syntax.StringParts(text)
		if !ok || texts[0] != "" {
			return nil, ok // the path is only a part of the text
		}
		longer := len(texts) == 2 && strings.HasPrefix(texts[1], "/") && strings.HasSuffix(texts[1], ".nix")
		return nil, longer || value == t.target && strings.Trim(strings.Join(texts, ""), "/") != ""
	case "function_expression":
		// map (path: import path args) (map (name: ./. + "/${name}") names)
		list, ok := t.mappedBy(parent)
		if !ok {
			return nil, false
		}
		return t.followList(list, value, g, depth+1)
	}
	return nil, false
}

// outOfBody is outOfParens for a value that let and the like pass through too.
func outOfBody(n syntax.Node) syntax.Node {
	for {
		parent := n.Parent()
		switch parent.Kind() {
		case "parenthesized_expression":
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != n {
				return n
			}
		default:
			return n
		}
		n = parent
	}
}

// followCall is follow for the argument n of the call applied.
func (t *tracer) followCall(n, applied, function syntax.Node, value string, g given, depth int) ([]loaded, bool) {
	if packaged, ok := loader(t.names, function); ok {
		switch t.reached(applied, g) {
		case no:
			return nil, true
		case unsure:
			return nil, false
		}
		arguments := argumentsAfter(applied)
		whole := applied
		for range arguments {
			whole = outOfParens(whole).Parent()
		}
		for i := range arguments {
			arguments[i] = t.passedOn(arguments[i], g)
		}
		return []loaded{{call{arguments, packaged}, whole}}, true
	}
	head, name, before := t.call(function, g)
	parameters, body, ok := t.function(head)
	if name != "" || !ok || len(before) >= len(parameters) || parameters[len(before)] == nil {
		return nil, false
	}
	switch t.reached(applied, g) {
	case no:
		return nil, true
	case unsure:
		return nil, false
	}
	b := parameters[len(before)]
	arguments := slices.Concat(before, []syntax.Node{n}, argumentsAfter(applied))
	inside := g
	for i, p := range parameters[:min(len(parameters), len(arguments))] {
		if _, running := g[p]; p != nil && running {
			return nil, false
		}
		inside = inside.with(p, source{from: arguments[i]})
	}
	inside = inside.knowing(b, value)
	var calls []loaded
	for _, r := range b.Var.Refs {
		use := t.tree.ExpressionSpanning(t.tree.OffsetAt(r.Range.Start), t.tree.OffsetAt(r.Range.End))
		more, ok := t.follow(use, value, inside, depth+1)
		if !ok {
			return nil, false
		}
		for _, c := range more {
			// The value of the function is the value of the file, which takes the rest.
			if len(arguments) > len(parameters) && !c.whole.IsZero() && outOfBody(c.whole) == outOfBody(body) {
				c.arguments = slices.Concat(c.arguments, arguments[len(parameters):])
				c.whole = applied
				for range argumentsAfter(applied) {
					c.whole = outOfParens(c.whole).Parent()
				}
			} else if outOfBody(c.whole) != outOfBody(body) {
				c.whole = syntax.Node{}
			}
			calls = append(calls, c)
		}
	}
	return calls, true
}

// passedOn returns the argument that n, a parameter of a function around the call, stands
// for, and any other expression as it is.
func (t *tracer) passedOn(n syntax.Node, g given) syntax.Node {
	for range maxFollowed {
		s, known := g[t.parameterAt(syntax.Unwrap(n))]
		if !known || s.kind != argumentSource || s.from.IsZero() {
			break
		}
		n = s.from
	}
	return n
}

// mappedBy returns the list that map makes with function.
func (t *tracer) mappedBy(function syntax.Node) (list syntax.Node, ok bool) {
	function = outOfParens(function)
	mapper, argument, ok := syntax.Application(function.Parent())
	if !ok || argument != function {
		return list, false
	}
	_, name, before := t.call(mapper, nil)
	list = function.Parent()
	switch {
	case len(before) == 0 && (name == "map" || name == "mapAttrsToList"):
		list = outOfParens(list).Parent()
		whole, _, applied := syntax.Application(list)
		return list, applied && whole == outOfParens(function.Parent())
	case len(before) == 1 && name == "forEach":
		return list, true
	}
	return list, false
}

// followList is follow for a list that has the path.
func (t *tracer) followList(list syntax.Node, value string, g given, depth int) (calls []loaded, ok bool) {
	if depth > maxFollowed || t.spent() {
		return nil, false
	}
	list = outOfBody(list)
	parent := list.Parent()
	if function, argument, ok := syntax.Application(parent); ok {
		if takesSources(t.names, function) && argument == list {
			return nil, true
		}
		_, name, before := t.call(function, g)
		after := argumentsAfter(parent)
		switch {
		case name == "map" && argument == list && len(before) == 1:
			return t.followElement(before[0], value, g, depth)
		case name == "forEach" && argument == list && len(before) == 0 && len(after) == 1:
			return t.followElement(after[0], value, g, depth)
		}
		return nil, false
	}
	if parent.Kind() == "binary_expression" && parent.ChildByFieldName("operator").Text() == "++" {
		return t.followList(parent, value, g, depth+1)
	}
	uses, ok := t.usesOfLet(list)
	if !ok {
		return nil, false
	}
	for _, use := range uses {
		more, ok := t.followList(use, value, g, depth+1)
		if !ok {
			return nil, false
		}
		calls = append(calls, more...)
	}
	return calls, true
}

// followElement is follow for what map gives to function.
func (t *tracer) followElement(function syntax.Node, value string, g given, depth int) (calls []loaded, ok bool) {
	if packaged, ok := loader(t.names, function); ok {
		return []loaded{{call: call{packaged: packaged}}}, true
	}
	head, name, before := t.call(function, g)
	parameters, _, ok := t.function(head)
	if name != "" || !ok || len(before) != len(parameters)-1 || parameters[len(before)] == nil {
		return nil, false
	}
	b := parameters[len(before)]
	for i, p := range parameters {
		if _, running := g[p]; p != nil && running {
			return nil, false
		}
		if i < len(before) {
			g = g.with(p, source{from: before[i]})
		}
	}
	g = g.with(b, source{text: value, known: true})
	for _, r := range b.Var.Refs {
		use := t.tree.ExpressionSpanning(t.tree.OffsetAt(r.Range.Start), t.tree.OffsetAt(r.Range.End))
		more, ok := t.follow(use, value, g, depth+1)
		if !ok {
			return nil, false
		}
		calls = append(calls, more...)
	}
	for i := range calls {
		calls[i].whole = syntax.Node{}
	}
	return calls, true
}

// reached reports whether the conditions around n that depend on what is known in g let
// the code get there. Other conditions hold for all files or for none.
func (t *tracer) reached(n syntax.Node, g given) verdict {
	result := yes
	need := func(condition syntax.Node, wanted bool) {
		if !t.dependsOn(condition, g, 0) {
			return
		}
		v := t.truth(condition, g)
		if !wanted {
			v = v.not()
		}
		result = min(result, v)
	}
	for !n.IsZero() {
		parent := n.Parent()
		switch parent.Kind() {
		case "if_expression":
			if condition := parent.ChildByFieldName("condition"); condition != n {
				need(condition, parent.ChildByFieldName("consequence") == n)
			}
		case "apply_expression":
			if function, argument, _ := syntax.Application(parent); argument == n {
				switch _, name, before := t.call(function, g); name {
				case "optional", "optionals", "optionalAttrs", "optionalString", "mkIf":
					if len(before) == 1 {
						need(before[0], true)
					}
				}
			}
		}
		n = parent
	}
	return result
}

// dependsOn reports whether n uses one of the parameters in g.
func (t *tracer) dependsOn(n syntax.Node, g given, depth int) (depends bool) {
	if depth > maxFollowed || t.spent() {
		return true
	}
	uses := func(n syntax.Node) {
		r := t.names.ReferenceAt(n.Range().Start)
		if r == nil || r.Target == nil {
			return
		}
		if _, in := g[r.Target]; in {
			depends = true
		} else if r.Target.Kind == scopes.LetBinding && !r.Target.Value.IsZero() && insideOf(r.Target, g) {
			depends = t.dependsOn(r.Target.Value, g, depth+1)
		}
	}
	if n.Kind() == "variable_expression" {
		uses(n)
		return depends
	}
	for _, child := range n.NamedChildren() {
		if depends = depends || t.dependsOn(child, g, depth); depends {
			break
		}
	}
	return depends
}

// insideOf reports whether b is defined inside of a function that has a parameter in g.
func insideOf(b *scopes.Binding, g given) bool {
	for s := b.DefScope; s != nil; s = s.Parent {
		for p := range g {
			if p.DefScope == s {
				return true
			}
		}
	}
	return false
}

// pathsFrom returns the paths that start with folder. It is not ok if there are none, or
// if folder has other uses, which may load what is there.
func (t *tracer) pathsFrom(folder string) (paths []syntax.Node, ok bool) {
	var folders []syntax.Node
	t.tree.Walk(func(n syntax.Node) bool {
		if to, static := t.staticPath(n); static && to == folder {
			folders = append(folders, n)
		} else if n.Kind() == "path_expression" && !static && strings.HasPrefix(path.Join(t.folder, n.Text()), folder+"/") {
			paths = append(paths, n)
		}
		return true
	})
	seen := map[int]bool{}
	for i := 0; i < len(folders); i++ {
		n := outOfBody(folders[i])
		if seen[n.StartByte()] {
			continue
		}
		seen[n.StartByte()] = true
		if len(folders) > traceFuel {
			return nil, false
		}
		parent := n.Parent()
		if function, argument, ok := syntax.Application(parent); ok {
			if argument != n {
				return nil, false
			}
			if takesSources(t.names, function) {
				continue
			}
			t.fuel = traceFuel
			head, name, before := t.call(function, nil)
			parameters, _, ok := t.function(head)
			if name != "" || !ok || len(before) >= len(parameters) || parameters[len(before)] == nil {
				return nil, false
			}
			folders = append(folders, t.usesOf(parameters[len(before)])...)
			continue
		}
		if uses, ok := t.usesOfLet(n); ok {
			folders = append(folders, uses...)
			continue
		}
		switch parent.Kind() {
		case "binary_expression":
			switch operator := parent.ChildByFieldName("operator").Text(); {
			case operator == "==" || operator == "!=":
			case operator == "+" && parent.ChildByFieldName("left") == n:
				paths = append(paths, parent)
			default:
				return nil, false
			}
		case "interpolation":
			paths = append(paths, parent.Parent())
		default:
			return nil, false
		}
	}
	return paths, len(paths) > 0
}

func (t *tracer) usesOf(b *scopes.Binding) (uses []syntax.Node) {
	for _, r := range b.Var.Refs {
		uses = append(uses, t.tree.ExpressionSpanning(t.tree.OffsetAt(r.Range.Start), t.tree.OffsetAt(r.Range.End)))
	}
	return uses
}

// usesOfLet returns the uses of the name that a let gives to value, if it is the only
// value of the name.
func (t *tracer) usesOfLet(value syntax.Node) (uses []syntax.Node, ok bool) {
	b, uses := t.names.NamedUses(t.tree, value)
	return uses, b != nil && b.Kind == scopes.LetBinding && len(b.Var.Defs) == 1
}
