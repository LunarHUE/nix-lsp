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
	// Helper returns the file with the only definition of a helper function, see
	// Helpers.
	Helper func(name string) *Source
}

// Result is what one file declares.
type Result struct {
	// Options have the path of the file in Declarations.
	Options []options.Doc
	// Reads are the files that the options also come from, and Wants the names of the
	// helper functions that were looked for.
	Reads, Wants []string
	// Parts are files that this one uses as submodules. What they declare is not at
	// the top of any configuration.
	Parts []string
}

// Extract returns the options that the modules in src declare.
func Extract(src *Source, work Workspace) Result {
	e := &evaluator{work: work, fuel: evalFuel, envs: map[syntax.Node]*env{}, helpers: map[string]*thunk{}, inside: map[any]bool{}}
	seen := map[string]bool{}
	emit := func(doc options.Doc) {
		key := strings.Join(doc.Loc, "\x00")
		if len(doc.Loc) < 2 || seen[key] {
			return
		}
		seen[key] = true
		doc.Declarations = []string{src.Path}
		e.result.Options = append(e.result.Options, doc)
	}
	for _, m := range moduleNodes(src.Tree) {
		e.module(&thunk{node: m.node, env: e.envAt(src, m.node)}, m.depth, emit)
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
	if !ok || s.option {
		return
	}
	if t := s.attrs["options"]; t != nil {
		e.emit(nil, t, emit)
	}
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

func sortedNames(s *set) []string { return slices.Sorted(maps.Keys(s.attrs)) }

// emit walks an options set.
func (e *evaluator) emit(path []string, t *thunk, emit func(options.Doc)) {
	s, ok := e.force(t).(*set)
	if !ok || len(path) > maxPath || len(e.result.Options) >= maxOptions {
		return
	}
	leave, ok := e.enter(s)
	if !ok {
		return
	}
	defer leave()
	if !s.option {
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
			if t := module.attrs["options"]; t != nil {
				e.emit(path, t, emit)
			}
		}
		e.open = e.open[:len(e.open)-1]
	}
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
func (e *evaluator) modulesOf(argument *thunk) []*set {
	var out []*set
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
		if isFile {
			if src := e.work.Load(string(file)); src != nil {
				e.result.Parts = append(e.result.Parts, src.Path)
			}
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
		out = append(out, s)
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

// importArgument returns what an expression like `import ./x.nix { }` imports.
func importArgument(node syntax.Node) (syntax.Node, bool) {
	for !node.IsZero() {
		f, argument, ok := syntax.Application(syntax.Unwrap(node))
		if !ok {
			break
		}
		if syntax.Unwrap(f).Text() == "import" {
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
		// Somebody may add the file later.
		e.result.Reads = append(e.result.Reads, path, filepath.Join(path, "default.nix"))
		return nil
	}
	e.result.Reads = append(e.result.Reads, src.Path)
	body := src.Tree.Body()
	return e.eval(body, e.envAt(src, body))
}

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
	name := o.path[len(o.path)-1]
	t, asked := e.helpers[name]
	if !asked {
		e.result.Wants = append(e.result.Wants, name)
		if src := e.work.Helper(name); src != nil {
			if found := helperNodes(src.Tree)[name]; len(found) == 1 {
				e.result.Reads = append(e.result.Reads, src.Path)
				t = &thunk{node: found[0], env: e.envAt(src, found[0])}
			}
		}
		e.helpers[name] = t
	}
	if v, isOutside := e.force(t).(outside); isOutside && slices.Equal(v.path, o.path) {
		return nil
	}
	return e.force(t)
}
