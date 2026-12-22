package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Analyze builds the scope tree and symbol table for a parsed file. It returns
// a non-nil *File even for a nil or empty tree.
func Analyze(tree *syntax.Tree) *File {
	return AnalyzeIn(dialect.Dialect{}, tree)
}

// AnalyzeIn is Analyze with the globals of dialect d.
//
// It goes over the tree twice: once to count, so that everything in the File is
// allocated at its final size, and once to fill it in. Tree.Walk allocates
// nothing, whereas a list of children for every node is a lot of garbage in an
// index of many files.
func AnalyzeIn(d dialect.Dialect, tree *syntax.Tree) *File {
	file := &File{Dialect: d}
	if tree == nil {
		file.Root = &Scope{Kind: ScopeRoot}
		file.Scopes = []*Scope{file.Root}
		return file
	}
	file.body = tree.Body()

	n := count(tree)
	a := analyzer{
		file:      file,
		scopes:    make([]Scope, 0, n.scopes),
		bindings:  make([]Binding, 0, n.bindings),
		variables: make([]Variable, 0, n.variables),
		uses:      make([]Reference, 0, n.references),
		envs:      make([]env, 0, 16),
	}
	file.Scopes = make([]*Scope, 0, n.scopes)
	if n.bindings > 0 {
		file.Bindings = make([]*Binding, 0, n.bindings)
	}
	if n.references > 0 {
		file.References = make([]*Reference, 0, n.references)
	}
	file.Root = a.open(0, Scope{Kind: ScopeRoot, Range: tree.Root().Range()})
	tree.Walk(a.visit)
	for a.height > 0 {
		a.leave()
	}
	a.link()
	return file
}

// counts says how many objects a file needs. A file with syntax errors can need
// fewer, because the analysis skips what it cannot place.
type counts struct{ scopes, bindings, variables, references int }

func count(tree *syntax.Tree) counts {
	n := counts{scopes: 1}
	define := func(set syntax.Node) {
		n.bindings++
		if set.Parent().Kind() != "attrset_expression" {
			n.variables++
		}
	}
	// inherited is the last inherited_attrs node. Its children are names, comments
	// and, in a file that Nix rejects, computed names.
	var inherited, inherit syntax.Node
	tree.Walk(func(node syntax.Node) bool {
		if !inherited.IsZero() && node.Parent() == inherited {
			if name, ok := staticName(node); ok {
				define(inherit.Parent())
				if inherit.Kind() == "inherit" && name != "" {
					n.references++
				}
			}
			return false
		}
		switch node.Kind() {
		case "variable_expression":
			n.references++
			return false
		case "let_expression", "rec_attrset_expression", "let_attrset_expression", "with_expression":
			n.scopes++
		case "function_expression":
			n.scopes++
			if !node.ChildByFieldName("universal").IsZero() {
				n.bindings++
				n.variables++
			}
		case "formal":
			n.bindings++
			n.variables++
		case "binding":
			define(node.Parent())
		case "inherited_attrs":
			inherited, inherit = node, node.Parent()
		}
		return true
	})
	return n
}

// analyzer carries mutable state during a single AnalyzeIn call.
type analyzer struct {
	file *File

	// The objects of the file, each kind in one block. The File points into the
	// blocks, so an object never moves.
	scopes    []Scope
	bindings  []Binding
	variables []Variable
	uses      []Reference
	// globals are the builtins the file uses.
	globals []*Binding

	// path holds the ancestors of the node being visited, outermost first, and
	// deep the ones that path has no room for. An array stays on the stack, where a
	// slice would not.
	path   [32]ancestor
	deep   []ancestor
	height int
	// envs holds the scopes around the node, outermost first.
	envs []env
}

// ancestor is a node around the one being visited.
type ancestor struct {
	node syntax.Node
	role role
	// depth is the index in envs of the scope its children are in, and outer that
	// of the scope in which `inherit name;` looks for name.
	depth, outer int32
	// first and second are the children to visit. Which roles use them is said
	// there.
	first, second syntax.Node
}

// role says how to treat the children of a node.
type role uint8

const (
	// inExpression visits every child. It covers ordinary expressions as well as
	// ERROR nodes, so malformed input still resolves what it can.
	inExpression role = iota
	// inChosen visits first and second as expressions.
	inChosen
	// inContainer is a let or an attribute set: its binding set, then second, the body.
	inContainer
	// afterSet is a container after its binding set.
	afterSet
	// inSet is a binding set.
	inSet
	// inBinding is a set entry with first, its attribute path, and second, its value.
	inBinding
	// inAttrpath visits the computed names of an attribute path.
	inAttrpath
	// inInherit has the names in first.
	inInherit
	// inInherited holds the names of an `inherit a b;`.
	inInherited
	// inFunction has its formals in first and its body in second.
	inFunction
	// inFormals visits the defaults of formal parameters.
	inFormals
	// inWith has its environment in first and its body in second, in a scope that
	// opens after the environment.
	inWith
)

// env is a scope around the node being visited.
type env struct {
	scope *Scope
	// File.Bindings[from:to] are its bindings.
	from, to int
	// index has the first definition of each variable of a scope that is too large
	// to search.
	index map[string]*Binding
}

// maxSearched is how many bindings a scope may have before it gets an index. Most
// have a few, and comparing those is cheaper than building a map.
const maxSearched = 32

// visit analyzes node and reports whether to visit its children.
func (a *analyzer) visit(node syntax.Node) bool {
	parent := node.Parent()
	for a.height > 0 && a.nearest().node != parent {
		a.leave()
	}
	if a.height == 0 {
		return a.push(ancestor{node: node}) // the root
	}
	in := a.nearest()
	switch in.role {
	case inExpression:
		return a.expression(node, in.depth)
	case inChosen:
		if node == in.first || node == in.second {
			return a.expression(node, in.depth)
		}
	case inContainer, afterSet:
		if in.role == inContainer && node.Kind() == "binding_set" {
			in.role = afterSet
			// Names are defined before any value is visited, so that a value can use
			// the names after it.
			a.defineSet(node, in.depth, setKind(in.node))
			return a.push(ancestor{node: node, role: inSet, depth: in.depth, outer: in.outer})
		}
		if node == in.second {
			return a.expression(node, in.depth)
		}
	case inSet:
		switch node.Kind() {
		case "binding":
			return a.push(ancestor{node: node, role: inBinding, depth: in.depth,
				first: node.ChildByFieldName("attrpath"), second: node.ChildByFieldName("expression")})
		case "inherit":
			// `inherit a;` is short for `a = a;`, and the second a is the one outside
			// this set.
			return a.push(ancestor{node: node, role: inInherit, depth: in.outer, first: node.ChildByFieldName("attrs")})
		case "inherit_from":
			// The names take their values from the source expression, so they are not
			// uses of anything themselves.
			return a.push(ancestor{node: node, role: inChosen, depth: in.depth, first: node.ChildByFieldName("expression")})
		}
	case inBinding:
		switch node {
		case in.first:
			return a.push(ancestor{node: node, role: inAttrpath, depth: in.depth})
		case in.second:
			return a.expression(node, in.depth)
		}
	case inAttrpath:
		return node.Kind() != "identifier" && a.expression(node, in.depth)
	case inInherit:
		return node == in.first && a.push(ancestor{node: node, role: inInherited, depth: in.depth})
	case inInherited:
		if name, ok := staticName(node); ok {
			a.use(name, node, in.depth, true)
		}
	case inFunction:
		switch node {
		case in.first:
			return a.push(ancestor{node: node, role: inFormals, depth: in.depth})
		case in.second:
			return a.expression(node, in.depth)
		}
	case inFormals:
		return node.Kind() == "formal" &&
			a.push(ancestor{node: node, role: inChosen, depth: in.depth, first: node.ChildByFieldName("default")})
	case inWith:
		switch node {
		case in.first:
			return a.expression(node, in.depth)
		case in.second:
			a.openWith(in)
			return a.expression(node, in.depth)
		}
	}
	return false
}

// push makes n an ancestor. It returns true, for visit to return.
func (a *analyzer) push(n ancestor) bool {
	if a.height < len(a.path) {
		a.path[a.height] = n
	} else {
		a.deep = append(a.deep, n)
	}
	a.height++
	return true
}

// nearest returns the last ancestor, for use until the next push.
func (a *analyzer) nearest() *ancestor {
	if a.height <= len(a.path) {
		return &a.path[a.height-1]
	}
	return &a.deep[len(a.deep)-1]
}

// leave ends the visit of the last ancestor.
func (a *analyzer) leave() {
	if n := a.nearest(); n.role == inWith {
		a.openWith(n) // a with that lacks its body is still a scope
	}
	if a.height > len(a.path) {
		a.deep = a.deep[:len(a.deep)-1]
	}
	a.height--
}

// expression analyzes an expression in the scope at depth.
func (a *analyzer) expression(node syntax.Node, depth int32) bool {
	switch kind := node.Kind(); kind {
	case "variable_expression":
		a.use(node.View(), node, depth, false)
		return false
	case "attrset_expression":
		// The names are attributes, not variables, so no scope opens.
		return a.push(ancestor{node: node, role: inContainer, depth: depth, outer: depth})
	case "let_expression", "rec_attrset_expression", "let_attrset_expression":
		scope := ScopeRecAttrs
		if kind == "let_expression" {
			scope = ScopeLet
		}
		a.open(depth+1, Scope{Kind: scope, Range: node.Range()})
		return a.push(ancestor{node: node, role: inContainer, depth: depth + 1, outer: depth, second: node.ChildByFieldName("body")})
	case "function_expression":
		a.open(depth+1, Scope{Kind: ScopeFunction, Range: node.Range()})
		f := ancestor{node: node, role: inFunction, depth: depth + 1,
			first: node.ChildByFieldName("formals"), second: node.ChildByFieldName("body")}
		a.defineParams(f.first, node.ChildByFieldName("universal"), f.depth)
		return a.push(f)
	case "with_expression":
		return a.push(ancestor{node: node, role: inWith, depth: depth,
			first: node.ChildByFieldName("environment"), second: node.ChildByFieldName("body")})
	}
	return a.push(ancestor{node: node, depth: depth})
}

// setKind returns the kind of a plain `name = value;` entry in container.
func setKind(container syntax.Node) BindingKind {
	switch container.Kind() {
	case "attrset_expression":
		return AttrBinding
	case "let_expression":
		return LetBinding
	}
	return RecAttr
}

// open adds a scope at depth, inside the one before it. The scopes that were at
// depth and deeper are done.
func (a *analyzer) open(depth int32, s Scope) *Scope {
	if depth > 0 {
		s.Parent = a.envs[depth-1].scope
	}
	scope := add(&a.scopes, s)
	a.file.Scopes = append(a.file.Scopes, scope)
	from := len(a.file.Bindings)
	a.envs = append(a.envs[:depth], env{scope: scope, from: from, to: from})
	return scope
}

// openWith opens the scope of a `with` after its environment, which is outside.
func (a *analyzer) openWith(f *ancestor) {
	f.role, f.depth = inChosen, f.depth+1
	a.open(f.depth, Scope{Kind: ScopeWith, Range: f.node.Range(), Env: f.first})
}

// defineSet defines the names of a binding set.
func (a *analyzer) defineSet(set syntax.Node, depth int32, kind BindingKind) {
	for _, entry := range set.NamedChildren() {
		switch entry.Kind() {
		case "binding":
			a.defineEntry(entry, depth, kind)
		case "inherit", "inherit_from":
			a.defineInherit(entry, depth, kind)
		}
	}
}

// defineEntry defines `name = value;` or `a.b.c = value;`.
func (a *analyzer) defineEntry(entry syntax.Node, depth int32, kind BindingKind) {
	path := entry.ChildByFieldName("attrpath")
	first := path.ChildByFieldName("attr")
	dotted := first.EndByte() != path.EndByte()
	if first.IsZero() || path.HasError() {
		// The first child may be something the parser could not read.
		attrs := path.NamedChildren()
		if len(attrs) == 0 {
			return
		}
		first, dotted = attrs[0], len(attrs) > 1
	}
	name, static := staticName(first)
	if !static {
		name = first.View()
	}
	a.define(depth, Binding{
		Name:      name,
		NameRange: first.Range(),
		AttrPath:  path.View(),
		Kind:      kind,
		Dynamic:   !static,
		Dotted:    dotted,
		Value:     entry.ChildByFieldName("expression"),
		entry:     entry,
	})
}

// defineInherit defines the names of `inherit a b;` or `inherit (e) a b;`.
func (a *analyzer) defineInherit(entry syntax.Node, depth int32, kind BindingKind) {
	if kind != AttrBinding {
		kind = InheritEntry
	}
	for _, attr := range entry.ChildByFieldName("attrs").NamedChildren() {
		if name, ok := staticName(attr); ok {
			a.define(depth, Binding{Name: name, NameRange: attr.Range(), AttrPath: name, Kind: kind, entry: entry})
		}
	}
}

// defineParams defines the parameters of `x:`, `{ a, b ? d }:` and
// `{ a, b ? d }@args:`.
func (a *analyzer) defineParams(formals, universal syntax.Node, depth int32) {
	for _, formal := range formals.NamedChildren() {
		if formal.Kind() != "formal" {
			continue
		}
		if name := formal.ChildByFieldName("name"); !name.IsZero() {
			a.defineParam(depth, FormalParam, name, formal.ChildByFieldName("default"))
		}
	}
	if universal.IsZero() {
		return
	}
	kind := AtPattern
	if formals.IsZero() {
		kind = Param
	}
	a.defineParam(depth, kind, universal, syntax.Node{})
}

func (a *analyzer) defineParam(depth int32, kind BindingKind, ident, value syntax.Node) {
	name := ident.View()
	a.define(depth, Binding{Name: name, NameRange: ident.Range(), AttrPath: name, Kind: kind, Value: value})
}

// define adds b to the file and, when it is a variable, to the scope at depth,
// which is the innermost one then.
func (a *analyzer) define(depth int32, b Binding) {
	in := &a.envs[depth]
	b.DefScope = in.scope
	p := add(&a.bindings, b)
	a.file.Bindings = append(a.file.Bindings, p)
	if p.Dynamic || p.Kind == AttrBinding {
		return
	}
	first := a.lookup(in, p.Name)
	if first == nil {
		first = p
		p.Var = add(&a.variables, Variable{})
	}
	p.Var = first.Var
	in.to = len(a.file.Bindings)
	if in.index != nil {
		if first == p {
			in.index[p.Name] = p
		}
	} else if in.to-in.from > maxSearched {
		in.index = make(map[string]*Binding, 2*maxSearched)
		for _, b := range slices.Backward(a.file.Bindings[in.from:in.to]) {
			if b.Var != nil {
				in.index[b.Name] = b
			}
		}
	}
}

// lookup returns the first definition of name in one scope, or nil.
func (a *analyzer) lookup(in *env, name string) *Binding {
	if in.index != nil {
		return in.index[name]
	}
	for _, b := range a.file.Bindings[in.from:in.to] {
		if b.Name == name && b.Var != nil {
			return b
		}
	}
	return nil
}

// use records that node, in the scope at depth, uses name.
func (a *analyzer) use(name string, node syntax.Node, depth int32, fromInherit bool) {
	if name == "" {
		return
	}
	target, uncertain := a.resolve(name, depth)
	a.file.References = append(a.file.References, add(&a.uses, Reference{
		Name:          name,
		Range:         node.Range(),
		Scope:         a.envs[depth].scope,
		Target:        target,
		WithUncertain: uncertain,
		FromInherit:   fromInherit,
	}))
}

// resolve looks name up lexically from the scope at depth outward. A lexical
// binding always wins (innermost first, so shadowing works). Failing that, a
// builtin resolves. Otherwise the name is unresolved, and uncertain iff any
// enclosing scope is a `with`.
func (a *analyzer) resolve(name string, depth int32) (first *Binding, withUncertain bool) {
	sawWith := false
	for i := depth; i >= 0; i-- {
		in := &a.envs[i]
		if in.scope.Kind == ScopeWith {
			sawWith = true
			continue
		}
		if first := a.lookup(in, name); first != nil {
			return first, false
		}
	}
	if b := a.builtin(name); b != nil {
		return b, false
	}
	return nil, sawWith
}

// builtin returns a shared binding for a Nix global, or nil if name is not one.
func (a *analyzer) builtin(name string) *Binding {
	for _, b := range a.globals {
		if b.Name == name {
			return b
		}
	}
	if _, lacks, ok := a.file.Dialect.Global(name); !ok || !lacks.OK() {
		return nil
	}
	global := &struct {
		binding  Binding
		variable Variable
		defs     [1]*Binding
	}{binding: Binding{Name: name, AttrPath: name, Kind: Builtin, DefScope: a.file.Root}}
	b := &global.binding
	global.defs[0], global.variable.Defs, b.Var = b, global.defs[:], &global.variable
	a.globals = append(a.globals, b)
	return b
}

// link fills in the lists that lead from a scope to its bindings and from a
// variable to its definitions and uses. The definitions are parts of
// File.Bindings, and the uses parts of one other list. Each part has no spare
// capacity, so appending to one copies it.
func (a *analyzer) link() {
	all := a.file.Bindings
	for i := 0; i < len(all); {
		scope, start := all[i].DefScope, i
		for ; i < len(all) && all[i].Var != nil && all[i].DefScope == scope; i++ {
			if v := all[i].Var; v.Defs == nil {
				v.Defs = all[i : i+1 : i+1]
			} else {
				v.Defs = append(v.Defs, all[i])
			}
		}
		if i == start {
			i++ // not a variable
		} else if scope.Bindings == nil {
			scope.Bindings = all[start:i:i]
		} else {
			scope.Bindings = append(scope.Bindings, all[start:i]...)
		}
	}

	resolved := 0
	for _, ref := range a.file.References {
		if ref.Target != nil {
			resolved++
		}
	}
	if resolved == 0 {
		return
	}
	// First let the length of each Refs count the uses, then give it that much room.
	free := make([]*Reference, resolved)
	for _, ref := range a.file.References {
		if ref.Target != nil {
			v := ref.Target.Var
			v.Refs = free[:len(v.Refs)+1]
		}
	}
	room := func(b *Binding) {
		if v := b.Var; v != nil && v.Defs[0] == b && v.Refs != nil {
			n := len(v.Refs)
			v.Refs, free = free[:0:n], free[n:]
		}
	}
	for _, b := range all {
		room(b)
	}
	for _, b := range a.globals {
		room(b)
	}
	for _, ref := range a.file.References {
		if ref.Target != nil {
			v := ref.Target.Var
			v.Refs = append(v.Refs, ref)
		}
	}
}

// add appends v to block and returns its address. A full block is left as it is
// and a new one started, since growing it would move what others point to.
func add[T any](block *[]T, v T) *T {
	if len(*block) == cap(*block) {
		*block = make([]T, 0, 8)
	}
	*block = append(*block, v)
	return &(*block)[len(*block)-1]
}

// staticName is syntax.StaticName without a copy of an ordinary name.
func staticName(node syntax.Node) (string, bool) {
	if node.Kind() == "identifier" && !node.HasError() {
		return node.View(), true
	}
	return syntax.StaticName(node)
}
