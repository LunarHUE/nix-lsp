package rename

import (
	"bytes"
	"context"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// plan collects what changes in one file when old becomes new. First the renamed
// names are marked, then finish checks them together and writes the edits.
type plan struct {
	ctx      context.Context
	tree     *syntax.Tree
	file     *scopes.File
	src      []byte
	old, new string

	// names holds every node that can define or use a variable, by start.
	names []syntax.Node
	// bindings finds a definition by where its name starts.
	bindings map[syntax.Position]*scopes.Binding

	renamed map[*scopes.Variable]bool
	// tokens are the names to change, by start. An inherited name is in inherited
	// instead, because it both defines and reads.
	tokens    map[int]syntax.Node
	inherited map[int]*inheritedName
	// arguments are the rec sets written as the argument of a renamed function,
	// which nothing else can read.
	arguments map[syntax.Node]bool

	seen map[string]bool
	// paths index the attribute paths of each set, built on first use.
	paths *pathIndex
	// outsideArgs is the number of arguments the file's own value takes before
	// the renamed function is called, or -1 when it stays inside the file.
	outsideArgs int
	// caller is set in a file that loads the function.
	caller bool
}

// inheritedName is an entry of `inherit x;` or `inherit (e) x;` with one of its
// two sides renamed, or both.
type inheritedName struct {
	attr           syntax.Node
	defines, reads bool
}

func newPlan(ctx context.Context, tree *syntax.Tree, file *scopes.File, old, new string) *plan {
	p := &plan{
		ctx: ctx, tree: tree, file: file, src: tree.Content(), old: old, new: new,
		bindings:    make(map[syntax.Position]*scopes.Binding, len(file.Bindings)),
		renamed:     map[*scopes.Variable]bool{},
		tokens:      map[int]syntax.Node{},
		inherited:   map[int]*inheritedName{},
		arguments:   map[syntax.Node]bool{},
		seen:        map[string]bool{},
		outsideArgs: -1,
	}
	for _, b := range file.Bindings {
		p.bindings[b.NameRange.Start] = b
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "variable_expression":
			p.names = append(p.names, n)
		case "attrpath", "inherited_attrs":
			p.names = append(p.names, n.NamedChildren()...)
		case "formal":
			p.names = append(p.names, n.ChildByFieldName("name"))
		case "function_expression":
			if universal := n.ChildByFieldName("universal"); !universal.IsZero() {
				p.names = append(p.names, universal)
			}
		}
		return true
	})
	slices.SortFunc(p.names, func(a, b syntax.Node) int { return a.StartByte() - b.StartByte() })
	return p
}

// nameAt returns the name that starts at pos.
func (p *plan) nameAt(pos syntax.Position) syntax.Node {
	at := p.tree.OffsetAt(pos)
	i, ok := slices.BinarySearchFunc(p.names, at, func(n syntax.Node, at int) int { return n.StartByte() - at })
	if !ok {
		return syntax.Node{}
	}
	return p.names[i]
}

func (p *plan) line(n syntax.Node) int { return n.Range().Start.Line + 1 }

// inherit returns the record of an inherited name, to mark a side of.
func (p *plan) inherit(attr syntax.Node) *inheritedName {
	entry := p.inherited[attr.StartByte()]
	if entry == nil {
		entry = &inheritedName{attr: attr}
		p.inherited[attr.StartByte()] = entry
	}
	return entry
}

// rename marks every definition and use of v, and everything outside its scope
// that knows it by name.
func (p *plan) rename(v *scopes.Variable) error {
	if p.renamed[v] {
		return nil
	}
	p.renamed[v] = true
	for _, def := range v.Defs {
		name := p.nameAt(def.NameRange.Start)
		if name.IsZero() {
			return refuse("%s is written in a way that cannot be renamed.", p.old)
		}
		if name.Parent().Kind() == "inherited_attrs" {
			p.inherit(name).defines = true
		} else {
			p.tokens[name.StartByte()] = name
		}
	}
	for _, ref := range v.Refs {
		name := p.nameAt(ref.Range.Start)
		if ref.FromInherit {
			p.inherit(name).reads = true
		} else {
			p.tokens[name.StartByte()] = name
		}
	}

	def := v.Defs[0]
	name := p.nameAt(def.NameRange.Start)
	switch def.DefScope.Kind {
	case scopes.ScopeRecAttrs:
		return p.renameAttr(name.Parent().Parent().Parent().Parent())
	case scopes.ScopeFunction:
		if def.Kind == scopes.FormalParam {
			return p.renameFormal(name.Parent().Parent().Parent(), def.DefScope)
		}
	}
	return nil
}

// renameAttr follows the readers of attribute old of a rec set.
func (p *plan) renameAttr(set syntax.Node) error {
	if set.Kind() == "let_attrset_expression" {
		if p.old == "body" || p.new == "body" {
			return refuse("Nix evaluates `let { }` to its body, so that name has a meaning of its own.")
		}
		return nil // only body leaves the set
	}
	if err := p.checkKeys(set); err != nil {
		return err
	}
	if p.arguments[set] {
		return nil
	}
	return p.follow(value{node: set})
}

// checkKeys refuses a set whose attributes are not all in sight.
func (p *plan) checkKeys(set syntax.Node) error {
	for _, entry := range set.Entries() {
		if entry.Kind() != "binding" {
			continue
		}
		first := entry.ChildByFieldName("attrpath").NamedChildren()
		if len(first) == 0 {
			continue
		}
		name, ok := syntax.StaticName(first[0])
		if !ok {
			return refuse("The set on line %d has a computed name, which could be %s or %s.", p.line(set), p.old, p.new)
		}
		if name == "__overrides" && set.Kind() == "rec_attrset_expression" {
			return refuse("The set on line %d has __overrides, which can replace %s.", p.line(set), p.old)
		}
	}
	return nil
}

// renameFormal follows the calls of a function and the uses of its @-name.
func (p *plan) renameFormal(function syntax.Node, scope *scopes.Scope) error {
	for _, b := range scope.Bindings {
		if b.Kind != scopes.AtPattern {
			continue
		}
		if err := p.followVariable(b.Var, value{}); err != nil {
			return err
		}
	}
	return p.follow(value{node: function, function: true})
}

// spell returns the part of a name node to replace, and the new text in the same
// spelling.
func (p *plan) spell(n syntax.Node, name string) (edit.Edit, error) {
	for n.Kind() == "interpolation" || n.Kind() == "parenthesized_expression" {
		n = n.ChildByFieldName("expression")
	}
	e := edit.Edit{Start: n.StartByte(), End: n.EndByte(), Text: name}
	switch {
	case !isName(n):
		e.Text = syntax.QuoteString(name)
	case syntax.IsPlainAttr(name):
	case n.Parent().Kind() == "attrpath" || n.Parent().Kind() == "inherited_attrs":
		e.Text = syntax.QuoteString(name)
	default:
		return e, notValid(name)
	}
	return e, nil
}

// spelled returns the whole text of a name node with name in it.
func (p *plan) spelled(n syntax.Node, name string) (string, error) {
	e, err := p.spell(n, name)
	return string(p.src[n.StartByte():e.Start]) + e.Text + string(p.src[e.End:n.EndByte()]), err
}

// finish checks that every name still means what it did and returns the edits.
func (p *plan) finish() ([]edit.Edit, error) {
	w := &writer{plan: p, converted: map[int]syntax.Node{}}
	w.findConversions()
	if err := p.checkResolution(w.converted); err != nil {
		return nil, err
	}
	edits, err := w.write()
	if err != nil {
		return nil, err
	}
	if len(edits) > 0 && !edit.Check(p.ctx, p.src, edits) {
		if err := p.ctx.Err(); err != nil {
			return nil, err
		}
		return nil, refuse("Renaming %s here would leave a syntax error.", p.old)
	}
	return edits, nil
}

// checkResolution looks up every use of either name as Nix will after the edits,
// and refuses when one would find another definition than now. converted holds the
// variables that end up in an `inherit`, by start.
func (p *plan) checkResolution(converted map[int]syntax.Node) error {
	existing := map[*scopes.Scope]*scopes.Variable{}
	for _, b := range p.file.Bindings {
		if b.Var != nil && b.Name == p.new {
			existing[b.DefScope] = b.Var
		}
	}
	renamed := map[*scopes.Scope]*scopes.Variable{}
	for v := range p.renamed {
		scope := v.Defs[0].DefScope
		if other := existing[scope]; other != nil {
			return refuse("%s is already defined next to %s, on line %d.", p.new, p.old, other.Defs[0].NameRange.Start.Line+1)
		}
		renamed[scope] = v
	}
	for _, ref := range p.file.References {
		var want *scopes.Variable
		if ref.Target != nil && ref.Target.Kind != scopes.Builtin {
			want = ref.Target.Var
		}
		if ref.Name != p.new && !p.renamed[want] {
			continue
		}
		scope := ref.Scope
		at := p.tree.OffsetAt(ref.Range.Start)
		if entry := p.inherited[at]; ref.FromInherit && entry != nil && entry.defines != entry.reads {
			// `inherit x;` turns into a binding, whose value sees its own set.
			scope = p.bindings[ref.Range.Start].DefScope
		} else if binding, ok := converted[at]; ok && binding.Parent().Parent().Kind() != "attrset_expression" {
			scope = scope.Parent
		}
		var got *scopes.Variable
		for ; scope != nil && got == nil; scope = scope.Parent {
			if got = existing[scope]; got == nil {
				got = renamed[scope]
			}
		}
		if got != want {
			return refuse("%s on line %d would refer to another definition after the rename.", p.new, ref.Range.Start.Line+1)
		}
	}
	return nil
}

func hasComment(gap []byte) bool {
	return bytes.ContainsAny(gap, "#/")
}
