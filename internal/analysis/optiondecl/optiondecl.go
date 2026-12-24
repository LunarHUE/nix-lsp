// Package optiondecl finds the options that Nix source declares. It evaluates only
// what names and describes an option: sets, strings, calls of functions that the
// source has, and the few functions of nixpkgs that declare options. Where a name
// depends on anything else it leaves the option out, so it may miss options but does
// not make them up.
package optiondecl

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	maxOptions = 5000 // per file
	maxPath    = 14   // names in the path of an option
)

// Source is a parsed file.
type Source struct {
	Path string // absolute
	Tree *syntax.Tree
}

// Workspace gives access to other files. Both functions return nil for a file that
// is not there or not part of the workspace.
type Workspace struct {
	// Load returns the file that an import of path reads.
	Load func(path string) *Source
	// Has reports whether Load has that file. It may be nil, and costs less than Load.
	Has func(path string) bool
	// Helper returns the files that define a helper function, see Helpers.
	Helper func(name string) []*Source
}

// Result is what one file declares.
type Result struct {
	// Options have the path of the file in Declarations.
	Options []options.Doc
	// Reads are the files that the options also come from, and Wants the names of the
	// helper functions that were looked for.
	Reads, Wants []string
	// Parts are files that this one uses as submodules, or whose options it puts at a
	// path of its own. What they declare is not at the top of any configuration.
	Parts []string
	// Unread are paths that may have options, or more of them, which nobody could read. A
	// path is the name of an option or a group for sure.
	Unread [][]string
	// Places say where submodules are written.
	Places []Place
}

// Place is a function, or a whole file, that returns the module of a submodule.
type Place struct {
	File  string // absolute
	Whole bool
	Start syntax.Position // of the function, if it is not the whole file
	Under []string        // the path of the submodule's own options starts with this
}

// Extract returns the options that the modules in src declare.
func Extract(src *Source, work Workspace) Result {
	e := &evaluator{work: work, fuel: evalFuel, envs: map[syntax.Node]*env{}, helpers: map[string]value{}, files: map[*set]string{}, inside: map[any]bool{}}
	seen := map[string]bool{}
	emit := func(doc options.Doc) {
		key := strings.Join(doc.Loc, "\x00")
		if seen[key] {
			return
		}
		seen[key] = true
		doc.Declarations = []string{src.Path}
		e.result.Options = append(e.result.Options, doc)
	}
	for _, m := range moduleNodes(src.Tree) {
		e.module(&thunk{node: m.node, env: e.envAt(src, m.node)}, m.depth, emit)
	}
	if e.fuel <= 0 {
		e.unreadGroups(e.result.Options)
	}
	for _, names := range []*[]string{&e.result.Reads, &e.result.Wants, &e.result.Parts} {
		slices.Sort(*names)
		*names = slices.Compact(*names)
	}
	return e.result
}

// module emits the options of a module, or of the modules in a set that nests them
// depth levels deep.
func (e *evaluator) module(t *thunk, depth int, emit func(options.Doc)) {
	v := e.force(t)
	if depth > 0 {
		if s, ok := v.(*set); ok {
			for _, name := range sortedNames(s) {
				e.module(s.attrs[name], depth-1, emit)
			}
		}
		return
	}
	s, ok := e.opened(v).(*set)
	if !ok || s.option || !mayBeModule(s) {
		return
	}
	before := len(e.result.Options)
	if t := s.attrs["options"]; t != nil {
		e.emit(nil, t, emit)
	}
	if own := e.result.Options[before:]; len(own) > 0 && (e.unreadTop || !e.importsKnown(s)) {
		e.unreadGroups(own)
	}
	e.unreadTop = false
	// Files in this list are modules of their own.
	inline, _ := e.force(s.attrs["imports"]).(list)
	for _, item := range inline.items {
		if e.depth < evalDepth && e.fuel > 0 {
			e.depth++
			e.module(item, 0, emit)
			e.depth--
		}
	}
}

// moduleNames are all that a module with options can have. Nix fails for any other name.
var moduleNames = []string{"_class", "_file", "config", "disabledModules", "freeformType", "imports", "key", "meta", "options"}

// mayBeModule reports whether s can be a module. A file can also return options for
// another one to put somewhere, and other values next to them.
func mayBeModule(s *set) bool {
	for name := range s.attrs {
		if !slices.Contains(moduleNames, name) {
			return s.attrs["options"] == nil
		}
	}
	return true
}

// importsKnown reports whether the source has everything that the module s consists of.
// If not, there may be more options in the groups that it declares some in.
func (e *evaluator) importsKnown(s *set) bool {
	if s.open || s.rest != nil || s.attrs["freeformType"] != nil {
		return false
	}
	t := s.attrs["imports"]
	if t == nil {
		return true
	}
	imports, ok := e.force(t).(list)
	if !ok || imports.open {
		return false
	}
	for _, item := range imports.items {
		switch v := e.force(item).(type) {
		case *set, function:
		case filePath:
			if !e.has(string(v)) {
				return false
			}
		case outside:
			// The modules of this flake are in files of the workspace too.
			if len(v.path) == 0 || v.path[0] != "self" && (len(v.path) < 2 || v.path[0] != "inputs" || v.path[1] != "self") {
				return false
			}
		default:
			// Those of nixpkgs are in the list of its options.
			if !strings.Contains(item.node.Text(), "modulesPath") {
				return false
			}
		}
	}
	return true
}

// has reports whether the workspace has the file that an import of path reads.
func (e *evaluator) has(path string) bool {
	if e.work.Has == nil && e.work.Load(path) != nil || e.work.Has != nil && e.work.Has(path) {
		return true
	}
	e.missing(path)
	return false
}

// missing notes a file that is not there. Somebody may add it later.
func (e *evaluator) missing(path string) {
	e.result.Reads = append(e.result.Reads, path, filepath.Join(path, "default.nix"))
}

// unread notes that nobody knows what options there are at path. What an option has
// below it does not matter. If not even the first names are known, the doubt is only
// about the groups that the module declares options in. Files that print or convert
// options look like this, and would otherwise put all groups in doubt.
func (e *evaluator) unread(path []string) {
	switch {
	case len(e.open) > 0:
	case len(path) == 0:
		e.unreadTop = true
	default:
		e.result.Unread = append(e.result.Unread, slices.Clone(path))
	}
}

// unreadGroups does so for the groups of these options.
func (e *evaluator) unreadGroups(docs []options.Doc) {
	seen := map[string]bool{}
	for _, doc := range docs {
		group := doc.Loc[:len(doc.Loc)-1]
		if key := options.Key(group); !seen[key] {
			seen[key] = true
			e.unread(group)
		}
	}
}

func sortedNames(s *set) []string { return slices.Sorted(maps.Keys(s.attrs)) }

// emit walks an options set.
func (e *evaluator) emit(path []string, t *thunk, emit func(options.Doc)) {
	outer := e.placing
	e.placing = len(path) > 0
	s, ok := e.force(t).(*set)
	e.placing = outer
	if !ok || len(path) > maxPath || len(e.result.Options) >= maxOptions {
		e.unread(path)
		return
	}
	leave, ok := e.enter(s)
	if !ok {
		e.unread(path)
		return
	}
	defer leave()
	if !s.option {
		if s.open || s.rest != nil {
			e.unread(path)
		}
		for _, name := range sortedNames(s) {
			e.emit(append(slices.Clip(path), name), s.attrs[name], emit)
		}
		return
	}
	if len(path) == 0 {
		return
	}
	emit(e.doc(path, s))
	if typ := s.attrs["type"]; typ != nil && !typ.unsure {
		e.emitType(path, typ, emit)
	}
}

// emitType emits the options that a type has below path.
func (e *evaluator) emitType(path []string, t *thunk, emit func(options.Doc)) {
	typ, ok := e.force(t).(*optionType)
	if !ok || len(typ.args) == 0 || len(path) > maxPath {
		return
	}
	last := typ.args[len(typ.args)-1]
	switch typ.name {
	case "attrsOf", "lazyAttrsOf":
		e.emitType(append(slices.Clip(path), "<name>"), last, emit)
	case "listOf", "nonEmptyListOf":
		e.emitType(append(slices.Clip(path), "*"), last, emit)
	case "nullOr", "uniq", "unique", "coercedTo":
		e.emitType(path, last, emit)
	case "addCheck":
		e.emitType(path, typ.args[0], emit)
	case "submodule", "submoduleWith":
		if e.containsItself(last) {
			return
		}
		e.open = append(e.open, last)
		for _, module := range e.modulesOf(last) {
			e.place(module.Place, path)
			if t := module.attrs["options"]; t != nil {
				e.emit(path, t, emit)
			}
		}
		e.open = e.open[:len(e.open)-1]
	}
}

// place notes that the options of the module at p are below path. A module can be in
// several options, and then the first counts.
func (e *evaluator) place(p Place, path []string) {
	same := func(old Place) bool { return old.File == p.File && old.Whole == p.Whole && old.Start == p.Start }
	if p.File != "" && !slices.ContainsFunc(e.result.Places, same) {
		p.Under = path
		e.result.Places = append(e.result.Places, p)
	}
}

// submodule is a module in the argument of a submodule type. Its place has no File if
// it is a plain set.
type submodule struct {
	*set
	Place
}

// containsItself reports whether emit is already inside of the submodule with this
// argument. When a function or a file made it, each level has an argument of its own
// with the same source.
func (e *evaluator) containsItself(argument *thunk) bool {
	same := 0
	for _, t := range e.open {
		if t == argument {
			return true
		}
		if !t.node.IsZero() && t.node == argument.node {
			same++
		}
	}
	return same > 1
}

// modulesOf returns the modules in the argument of a submodule type, with those they
// import.
func (e *evaluator) modulesOf(argument *thunk) []submodule {
	var out []submodule
	var add func(t *thunk, depth int)
	add = func(t *thunk, depth int) {
		if depth > 8 || len(out) >= 100 {
			return
		}
		v := e.force(t)
		file, isFile := v.(filePath)
		if isFile {
			v = e.load(string(file))
		} else if argument, ok := importArgument(t.node); ok {
			file, isFile = e.eval(argument, t.env).(filePath)
		}
		var at Place
		if isFile {
			if src := e.work.Load(string(file)); src != nil {
				e.result.Parts = append(e.result.Parts, src.Path)
				at = Place{File: src.Path, Whole: true}
			}
		} else if f, ok := v.(function); ok {
			at = Place{File: f.env.src.Path, Start: f.node.Range().Start}
		}
		if l, ok := v.(list); ok {
			for _, item := range l.items {
				add(item, depth+1)
			}
			return
		}
		s, ok := e.opened(v).(*set)
		if !ok {
			return
		}
		out = append(out, submodule{s, at})
		if s.attrs["imports"] != nil {
			add(s.attrs["imports"], depth+1)
		}
		// This is the argument of submoduleWith.
		if s.attrs["modules"] != nil && s.attrs["options"] == nil {
			add(s.attrs["modules"], depth+1)
		}
	}
	add(argument, 0)
	return out
}

// importArgument returns what an expression like `import ./x.nix { }` or
// `callPackage ./x.nix { }` imports.
func importArgument(node syntax.Node) (syntax.Node, bool) {
	for !node.IsZero() {
		f, argument, ok := syntax.Application(syntax.Unwrap(node))
		if !ok {
			break
		}
		f = syntax.Unwrap(f)
		if f.Text() == "import" || syntax.Unwrap(argument).Kind() == "path_expression" && callsFiles(calledName(f)) {
			return argument, true
		}
		node = f
	}
	return syntax.Node{}, false
}

// doc describes the option that mkOption makes from the set s.
func (e *evaluator) doc(path []string, s *set) options.Doc {
	doc := options.Doc{Loc: path}
	field := func(name string) *thunk {
		if t := s.attrs[name]; t != nil && !t.unsure {
			return t
		}
		return nil
	}
	switch about := e.force(field("description")).(type) {
	case text:
		doc.Description = strings.TrimSpace(about.s)
	case markup:
		doc.Description = strings.TrimSpace(about.text.s)
	}
	if t := field("type"); t != nil {
		if doc.Type, _ = e.describe(t); doc.Type == "" {
			about, _ := e.source(t)
			doc.Type = oneLine(about)
		}
	}
	fallback := s.attrs["defaultText"]
	if fallback == nil {
		fallback = s.attrs["default"]
	}
	if fallback != nil {
		doc.Default, doc.DefaultIsMD = e.source(fallback)
	}
	// Without the source nobody knows whether there is a default.
	doc.DefaultUnknown = doc.Default == "" && (fallback != nil || s.open || s.rest != nil)
	if t := field("example"); t != nil {
		doc.Example, doc.ExampleIsMD = e.source(t)
	}
	doc.ReadOnly = e.force(field("readOnly")) == constant("true")
	return doc
}

// load returns the value of the file that an import of path reads.
func (e *evaluator) load(path string) value {
	src := e.work.Load(path)
	if src == nil {
		e.missing(path)
		return nil
	}
	e.result.Reads = append(e.result.Reads, src.Path)
	body := src.Tree.Body()
	v := e.eval(body, e.envAt(src, body))
	e.ofFile(v, src)
	return v
}

// MaxHelpers is how many definitions of a helper function are worth a look.
const MaxHelpers = 8

// several holds the functions that a name may stand for. A call is known if only one of
// them takes the argument, and an option if it is one for all of them.
type several []value

// helper returns the function of the workspace that a name from outside stands for.
func (e *evaluator) helper(o outside) value {
	if len(o.path) == 0 {
		return nil
	}
	switch o.path[0] {
	case "inputs":
		if len(o.path) < 2 || o.path[1] != "self" {
			return nil
		}
	case "pkgs", "builtins":
		return nil
	}
	key := strings.Join(o.path, ".")
	v, asked := e.helpers[key]
	if asked {
		return v
	}
	e.helpers[key] = nil // for a definition that asks for itself
	defined := e.definitions(o.path)
	var found several
	for _, t := range defined {
		v := e.force(t)
		if other, isOutside := v.(outside); isOutside && slices.Equal(other.path, o.path) {
			v = nil
		}
		found = append(found, v)
	}
	switch len(found) {
	case 0:
	case 1:
		v = found[0]
	default:
		v = found
	}
	e.helpers[key] = v
	return v
}

// definitions returns what the workspace defines the last name of path as. In
// `lib.my.options.mkOpt` a definition in options.nix comes before others.
func (e *evaluator) definitions(path []string) []*thunk {
	name := path[len(path)-1]
	e.result.Wants = append(e.result.Wants, name)
	sources := e.work.Helper(name)
	named := slices.DeleteFunc(slices.Clone(sources), func(src *Source) bool {
		return !slices.Contains(path[:len(path)-1], importName(src.Path)[1:])
	})
	if len(named) > 0 {
		sources = named
	}
	var found []*thunk
	seen := map[string]bool{}
	for _, src := range sources {
		e.result.Reads = append(e.result.Reads, src.Path)
		for _, node := range helperNodes(src.Tree)[name] {
			if isHelper(node) {
				if seen[node.Text()] {
					continue
				}
				seen[node.Text()] = true
			}
			found = append(found, &thunk{node: node, env: e.envAt(src, node)})
		}
	}
	if len(found) > MaxHelpers {
		return nil
	}
	return found
}

// applyEach calls the functions that take the argument.
func (e *evaluator) applyEach(functions several, argument *thunk) value {
	var results several
	options := 0
	for _, f := range functions {
		if !e.takes(f, argument) {
			continue
		}
		switch v := e.apply(f, argument).(type) {
		case text, constant, markup:
			// This one does not declare anything.
		case several:
			results = append(results, v...)
		case *set:
			if v.option {
				options++
			}
			results = append(results, v)
		default:
			results = append(results, v)
		}
	}
	switch {
	case len(results) == 0 || len(results) > MaxHelpers || slices.Contains(results, nil):
		return nil
	case len(results) == 1:
		return results[0]
	case options == len(results):
		return e.sharedOption(results)
	case options > 0:
		return nil
	}
	return results
}

// takes reports whether a call of f with the argument is not an error.
func (e *evaluator) takes(v value, argument *thunk) bool {
	f, ok := v.(function)
	if !ok {
		return true
	}
	formals := f.node.ChildByFieldName("formals")
	if formals.IsZero() {
		return true
	}
	var given *set
	switch v := e.force(argument).(type) {
	case nil, outside, several:
		return true // it can be any set
	case *set:
		given = v
	default:
		return false
	}
	taken := map[string]bool{}
	for _, formal := range formals.NamedChildren() {
		name := formal.ChildByFieldName("name").Text()
		taken[name] = true
		if formal.Kind() == "formal" && given.attrs[name] == nil && !given.open && given.rest == nil && formal.ChildByFieldName("default").IsZero() {
			return false
		}
	}
	if formals.ChildByFieldName("ellipses").IsZero() {
		for name, t := range given.attrs {
			if !taken[name] && !t.unsure {
				return false
			}
		}
	}
	return true
}

// sharedOption returns an option with what all of these say about it.
func (e *evaluator) sharedOption(all several) value {
	shared := &set{attrs: map[string]*thunk{}, option: true}
	for _, v := range all {
		s := v.(*set)
		shared.open = shared.open || s.open || s.rest != nil
		for name, t := range s.attrs {
			if old := shared.attrs[name]; old == nil {
				shared.attrs[name] = t
			}
		}
	}
	for name, t := range shared.attrs {
		for _, v := range all {
			if !same(e.force(t), e.force(v.(*set).attrs[name])) {
				shared.attrs[name] = &thunk{state: done, unsure: true}
				break
			}
		}
	}
	return shared
}

// same reports whether two values are surely equal.
func same(a, b value) bool {
	switch a := a.(type) {
	case text:
		return a == b && a.exact
	case constant, *optionType:
		return a == b
	}
	return false
}
