package rename

import (
	"fmt"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// flow.go finds who reads an attribute of a set, or passes an argument to a
// function, by following the set or function from the expression that makes it to
// every place its value reaches. A place the rules do not cover ends in a refusal.

// step is one operation that leads from a value to the renamed set or function:
// a call, or the selection of attr.
type step struct {
	call bool
	attr string
}

// value is an expression whose value holds the renamed set or function, steps
// away.
type value struct {
	node  syntax.Node
	steps []step
	// function tells a function with a renamed argument from a set with a
	// renamed attribute.
	function bool
	// fills means the next call is callPackage's, which passes arguments that
	// its caller leaves out.
	fills bool
}

// maxSteps bounds how deep a value may nest. `f = x: f;` would go on forever.
const maxSteps = 16

// in returns v as part of a larger value, at node.
func (v value) in(node syntax.Node, outer ...step) value {
	v.node = node
	if len(outer) > 0 {
		v.steps = append(outer, v.steps...)
	}
	return v
}

func attrSteps(names []string) []step {
	steps := make([]step, len(names))
	for i, name := range names {
		steps[i].attr = name
	}
	return steps
}

func (v value) key() string {
	var key strings.Builder
	fmt.Fprint(&key, v.node.StartByte(), " ", v.node.EndByte(), " ", v.node.Kind(), v.function, v.fills)
	for _, s := range v.steps {
		fmt.Fprintf(&key, " %v%q", s.call, s.attr)
	}
	return key.String()
}

func (p *plan) followVariable(variable *scopes.Variable, v value) error {
	next, err := p.uses(variable, v)
	if err != nil {
		return err
	}
	return p.follow(next...)
}

// follow visits every place the values reach.
func (p *plan) follow(queue ...value) error {
	if p.tree.Root().HasError() {
		return refuse("The file has a syntax error, so not every use of %s can be found.", p.old)
	}
	for len(queue) > 0 {
		v := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if key := v.key(); p.seen[key] {
			continue
		} else {
			p.seen[key] = true
		}
		if len(v.steps) > maxSteps {
			return p.lost(v.node, v)
		}
		if len(p.seen)%1000 == 0 && p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		next, err := p.next(v)
		if err != nil {
			return err
		}
		queue = append(queue, next...)
	}
	return nil
}

// lost refuses because v reaches node, where the rules end.
func (p *plan) lost(node syntax.Node, v value) error {
	if v.function {
		return refuse("%s is an argument that callers pass by name, and the use of the function on line %d hides what it is called with.", p.old, p.line(node))
	}
	return refuse("%s can be read by name from its set, and the use of the set on line %d hides which names it reads.", p.old, p.line(node))
}

// next returns the larger values v.node is part of.
func (p *plan) next(v value) ([]value, error) {
	node, parent := v.node, v.node.Parent()
	is := func(field string) bool { return parent.ChildByFieldName(field) == node }
	switch parent.Kind() {
	case "source_code":
		return nil, p.leaves(v)
	case "parenthesized_expression":
		return []value{v.in(parent)}, nil
	case "let_expression", "with_expression", "assert_expression":
		if is("body") {
			return []value{v.in(parent)}, nil
		}
	case "function_expression":
		if is("body") {
			return []value{v.in(parent, step{call: true})}, nil
		}
	case "binding":
		if names, ok := syntax.StaticPath(parent.ChildByFieldName("attrpath")); ok && is("expression") {
			return p.defined(parent, names, v)
		}
	case "select_expression", "has_attr_expression":
		if !is("expression") {
			break
		}
		rest, inside, err := p.read(parent.ChildByFieldName("attrpath").NamedChildren(), v)
		if err != nil || !inside || parent.Kind() == "has_attr_expression" {
			return nil, err
		}
		return []value{rest.in(parent)}, nil
	case "inherit_from":
		if !is("expression") {
			break
		}
		var all []value
		for _, attr := range parent.ChildByFieldName("attrs").NamedChildren() {
			rest, inside, err := p.read([]syntax.Node{attr}, v)
			if err != nil {
				return nil, err
			}
			if !inside {
				continue
			}
			next, err := p.defined(parent, []string{v.steps[0].attr}, rest, attr)
			if err != nil {
				return nil, err
			}
			all = append(all, next...)
		}
		return all, nil
	default:
		if function, argument, ok := syntax.Application(parent); ok && function == node {
			return p.called(parent, argument, v)
		}
	}
	return nil, p.lost(parent, v)
}

// leaves handles a value that is part of what the whole file evaluates to.
func (p *plan) leaves(v value) error {
	if !v.function {
		return refuse("%s is an attribute of a set that other files can read.", p.old)
	}
	for _, s := range v.steps {
		if !s.call {
			return refuse("%s is an argument that callers pass by name, and the callers of this function are not known.", p.old)
		}
	}
	if p.caller {
		return refuse("%s is an argument that callers pass by name, and this file hands the function on, so not all callers are known.", p.old)
	}
	if p.outsideArgs >= 0 && p.outsideArgs != len(v.steps) {
		return p.lost(v.node, v)
	}
	p.outsideArgs = len(v.steps)
	return nil
}

// read selects path from v. It reports whether the result still holds the renamed
// set or function, and renames the attribute when it is the one selected.
func (p *plan) read(path []syntax.Node, v value) (rest value, inside bool, err error) {
	for _, attr := range path {
		name, ok := syntax.StaticName(attr)
		if !ok {
			return v, false, p.lost(attr, v)
		}
		if len(v.steps) > 0 {
			if v.steps[0].call {
				return v, false, p.lost(attr, v)
			}
			if v.steps[0].attr != name {
				return v, false, nil
			}
			v.steps = v.steps[1:]
			continue
		}
		if v.function || name == p.new {
			return v, false, p.lost(attr, v)
		}
		if name == p.old {
			if attr.Parent().Kind() == "inherited_attrs" {
				p.inherit(attr).reads = true
			} else {
				p.tokens[attr.StartByte()] = attr
			}
		}
		return v, false, nil
	}
	return v, true, nil
}

// defined handles a value bound to the attribute path names by entry, which is a
// binding or an inherit. For an inherit, attr is the one name of the path.
func (p *plan) defined(entry syntax.Node, names []string, v value, attr ...syntax.Node) ([]value, error) {
	set := entry.Parent().Parent()
	if p.paths == nil {
		p.paths = indexPaths(p.tree)
	}
	if p.paths.shared(set, names) {
		return nil, p.lost(entry, v)
	}
	var next []value
	switch set.Kind() {
	case "let_expression", "rec_attrset_expression", "let_attrset_expression":
		first := entry.ChildByFieldName("attrpath")
		if len(attr) > 0 {
			first = attr[0]
		}
		b := p.bindings[first.Range().Start]
		if b == nil || b.Var == nil {
			return nil, p.lost(entry, v)
		}
		uses, err := p.uses(b.Var, v.in(v.node, attrSteps(names[1:])...))
		if err != nil {
			return nil, err
		}
		next = uses
	}
	switch {
	case set.Kind() == "attrset_expression", set.Kind() == "rec_attrset_expression":
		next = append(next, v.in(set, attrSteps(names)...))
	case set.Kind() == "let_attrset_expression" && names[0] == "body":
		next = append(next, v.in(set, attrSteps(names[1:])...))
	}
	return next, nil
}

// uses returns v at every use of variable.
func (p *plan) uses(variable *scopes.Variable, v value) ([]value, error) {
	var next []value
	for _, ref := range variable.Refs {
		name := p.nameAt(ref.Range.Start)
		if !ref.FromInherit {
			next = append(next, v.in(name))
			continue
		}
		// An inherit of an inherit of a variable nests only as deep as the sets do.
		more, err := p.defined(name.Parent().Parent(), []string{ref.Name}, v, name)
		if err != nil {
			return nil, err
		}
		next = append(next, more...)
	}
	return next, nil
}

// called handles a call of v.
func (p *plan) called(call, argument syntax.Node, v value) ([]value, error) {
	if len(v.steps) > 0 {
		if !v.steps[0].call {
			return nil, p.lost(call, v)
		}
		v.steps, v.fills = v.steps[1:], false
		return []value{v.in(call)}, nil
	}
	if !v.function {
		return nil, p.lost(call, v)
	}
	return nil, p.passed(call, syntax.Unwrap(argument), v)
}

// passed renames the attribute old of the set a function is called with.
func (p *plan) passed(call, set syntax.Node, v value) error {
	if set.Kind() != "attrset_expression" && set.Kind() != "rec_attrset_expression" {
		return p.lost(call, v)
	}
	if err := p.checkKeys(set); err != nil {
		return err
	}
	found := false
	for _, entry := range set.Entries() {
		names := entry.ChildByFieldName("attrs").NamedChildren()
		if entry.Kind() == "binding" {
			names = entry.ChildByFieldName("attrpath").NamedChildren()[:1]
		}
		for _, attr := range names {
			name, ok := syntax.StaticName(attr)
			switch {
			case !ok || name == p.new:
				return refuse("The call on line %d already passes %s.", p.line(call), p.new)
			case name != p.old:
				continue
			}
			found = true
			if set.Kind() == "rec_attrset_expression" {
				p.arguments[set] = true
				if err := p.rename(p.bindings[attr.Range().Start].Var); err != nil {
					return err
				}
			} else if entry.Kind() == "binding" {
				p.tokens[attr.StartByte()] = attr
			} else {
				p.inherit(attr).defines = true
			}
		}
	}
	if !found && v.fills {
		return refuse("callPackage on line %d fills in %s by its name.", p.line(call), p.old)
	}
	return nil
}

// pathIndex knows the attribute paths written in every set.
type pathIndex struct {
	// full counts a path, and part has every path that a longer one starts with.
	full map[string]int
	part map[string]bool
}

func indexPaths(tree *syntax.Tree) *pathIndex {
	x := &pathIndex{full: map[string]int{}, part: map[string]bool{}}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "binding" {
			return true
		}
		if names, ok := syntax.StaticPath(n.ChildByFieldName("attrpath")); ok {
			key := setKey(n.Parent().Parent())
			for i, name := range names {
				key += fmt.Sprintf(".%q", name)
				if i+1 < len(names) {
					x.part[key] = true
				} else {
					x.full[key]++
				}
			}
		}
		return true
	})
	return x
}

func setKey(set syntax.Node) string { return fmt.Sprint(set.StartByte(), " ", set.EndByte()) }

// shared reports whether another entry of set adds to or contains the value at
// names, as `a = { }; a.b = 1;` does.
func (x *pathIndex) shared(set syntax.Node, names []string) bool {
	key := setKey(set)
	for i, name := range names {
		key += fmt.Sprintf(".%q", name)
		if i+1 < len(names) && x.full[key] > 0 {
			return true
		}
	}
	return x.full[key] > 1 || x.part[key]
}
