package server

import (
	"bytes"
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rename"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// passed.go finds what the parameters of a file stand for by looking at its callers. It
// answers only when it can read every call in the workspace and all of them pass the
// same thing, since a wrong answer is worse than none.

// maxMentions is how many files may have to be read to find the callers of one file.
const maxMentions = 500

// passedArguments keeps what is known about the callers of files. All of it follows from
// the files on disk and in the editor, so a change drops what may depend on it.
type passedArguments struct {
	// indexed counts the changes to what the word index has on closed files.
	indexed atomic.Uint64

	mu        sync.Mutex
	version   uint64 // counts the changes to what is below; an answer for an older one is not kept
	from      passedFrom
	open      map[string]openFile
	callers   map[string]callerList // by the path of the file that is called
	closed    map[closedCaller]callerList
	answers   map[passedQuestion]passedAnswer
	places    map[passedQuestion]passedPlace
	overrides map[string]bool // by the name of an argument
}

// openFile is an open file as it was at the last question. It does not keep the file in
// memory, since no question may come after the user closes it.
type openFile struct {
	file      weak.Pointer[facts.File]
	overrides bool // the text has an override
}

func openFileOf(file *facts.File) openFile {
	return openFile{weak.Make(file), bytes.Contains(file.Content(), []byte("override"))}
}

// passedFrom is what all answers follow from, apart from the open files.
type passedFrom struct {
	indexed uint64
	disk    *project.State
	places  any
}

// passedQuestion asks for a parameter of the file target.
type passedQuestion struct {
	target string
	args   int
	path   string // the names, with a zero byte after each
}

type passedAnswer struct {
	origin scopes.Origin
	// inside says that a longer path may have an answer.
	inside bool
	// through are the files whose callers were looked for.
	through []string
	// overridable says that an override of a package anywhere could change it.
	overridable bool
}

// closedCaller asks for the calls of target in a file that is not open. An edit in the
// editor does not change them.
type closedCaller struct{ path, target string }

// callerList has the calls of a file, or known is false.
type callerList struct {
	known bool
	calls []knownCall
}

// knownCall is what is kept of a call. Its syntax tree would take too much memory.
type knownCall struct {
	path     string // of the file it is in
	index    int    // among the calls in that file
	packaged bool
	sets     []passedSet // the arguments
}

// passedSet has the names in an argument that is a plain set.
type passedSet struct {
	names []string
	all   bool // there are no others
}

// scopesOf returns the names in doc, with what its callers pass to it.
func (h *Handler) scopesOf(ctx context.Context, doc *document) (*scopes.File, error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil || !doc.isNix() {
		return names, err
	}
	names = names.WithInputs(inputsAt(doc.state, doc.path))
	if doc.isFlake() {
		return names, nil
	}
	search := h.passedSearch(ctx, doc)
	return names.WithPassed(func(p scopes.Parameter) scopes.Origin { return search.ask(doc.path, p, nil).origin }), nil
}

// passedSearch answers the questions of one request.
type passedSearch struct {
	h     *Handler
	ctx   context.Context
	doc   *document
	files map[string]*callerFile
}

func (h *Handler) passedSearch(ctx context.Context, doc *document) *passedSearch {
	return &passedSearch{h: h, ctx: ctx, doc: doc, files: map[string]*callerFile{}}
}

// callerFile is a file that may call another one.
type callerFile struct {
	path     string
	file     *facts.File
	mentions pathMentions
	// calls holds the calls of a target, by its path.
	calls map[string][]call
	// literals has the paths without a value in them, if walked is set.
	literals []syntax.Node
	walked   bool
}

func (f *callerFile) pathLiterals(tree *syntax.Tree) []syntax.Node {
	if !f.walked {
		f.walked = true
		tree.Walk(func(n syntax.Node) bool {
			if n.Kind() == "path_expression" {
				if _, static := imports.RefOf(n); static {
					f.literals = append(f.literals, n)
				}
			}
			return true
		})
	}
	return f.literals
}

// trail is the way from the question of the user to this one.
type trail []passedQuestion

// ask returns where the parameter p of the file target comes from. It tries the start of
// the path first, because most answers are about that.
func (s *passedSearch) ask(target string, p scopes.Parameter, way trail) passedAnswer {
	var answer passedAnswer
	var through []string
	overridable := false
	for n := range len(p.Path) + 1 {
		answer = s.exactly(passedQuestion{target, p.Args, joinNames(p.Path[:n])}, p.Path[:n], way)
		through, overridable = append(through, answer.through...), overridable || answer.overridable
		if answer.origin.Kind != scopes.OriginUnknown {
			answer.origin = answer.origin.Select(p.Path[n:]...)
			break
		}
		if !answer.inside {
			break
		}
	}
	answer.through, answer.overridable = through, overridable
	return answer
}

func joinNames(names []string) string {
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(0)
	}
	return b.String()
}

// exactly answers one question, from what is kept if possible.
func (s *passedSearch) exactly(q passedQuestion, path []string, way trail) passedAnswer {
	if slices.Contains(way, q) {
		return passedAnswer{} // the file gets the value from itself
	}
	kept := &s.h.passed
	kept.mu.Lock()
	version := kept.follow(s.doc.snap, s.h.own.places.Load())
	answer, known := kept.answers[q]
	kept.mu.Unlock()
	if known {
		return answer
	}
	if len(way) >= maxImportHops {
		return passedAnswer{}
	}
	answer, short := s.compute(q, path, append(slices.Clip(way), q))
	if s.ctx.Err() != nil || short {
		return answer
	}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if kept.version == version {
		kept.answers[q] = answer
	}
	return answer
}

// compute asks every caller. short says that the way got too long, so that the same
// question from nearer by may have an answer.
func (s *passedSearch) compute(q passedQuestion, path []string, way trail) (answer passedAnswer, short bool) {
	answer.through = []string{q.target}
	list := s.callersOf(q.target)
	if !list.known || len(list.calls) == 0 {
		return answer, false
	}
	inside := true
	for _, c := range list.calls {
		if q.args >= len(c.sets) {
			return answer, false
		}
		answer.overridable = answer.overridable || c.packaged
		set := c.sets[q.args]
		if len(path) > 0 && set.all && !slices.Contains(set.names, path[0]) {
			return answer, false
		}
		inside = inside && len(path) == 0 && set.all
	}
	if answer.overridable && len(path) > 0 && s.overridden(path[0]) {
		return answer, false
	}
	if inside {
		answer.inside = true // each argument is a set, which has no origin of its own
		return answer, false
	}
	var agreed scopes.Origin
	unknown := false // of some call
	for i, c := range list.calls {
		o, inside, through, tooLong := s.passedBy(c, q, path, way)
		short = short || tooLong
		answer.through = append(answer.through, through...)
		switch {
		case o.Kind != scopes.OriginUnknown && (i == 0 || unknown):
			agreed = o
		case o.Kind != scopes.OriginUnknown && !agreed.Same(o):
			return answer, short
		case o.Kind == scopes.OriginUnknown && !inside:
			return answer, short
		}
		unknown = unknown || o.Kind == scopes.OriginUnknown
	}
	if unknown {
		answer.inside = true
	} else {
		answer.origin = agreed
	}
	return answer, short
}

// passedBy returns what one call passes.
func (s *passedSearch) passedBy(c knownCall, q passedQuestion, path []string, way trail) (o scopes.Origin, inside bool, through []string, short bool) {
	in, calls, names := s.callsOf(c, q.target)
	if in == nil || q.args >= len(calls[c.index].arguments) {
		return o, false, nil, false
	}
	names = names.WithInputs(inputsAt(s.doc.state, c.path)).WithPassed(func(p scopes.Parameter) scopes.Origin {
		answer := s.ask(c.path, p, way)
		through = append(through, answer.through...)
		short = short || len(way) >= maxImportHops
		return answer.origin
	})
	o, inside = names.ArgumentOrigin(calls[c.index].arguments[q.args], path)
	switch o.Kind {
	case scopes.OriginConfig:
		if s.h.own.under(c.path, o.Module()) != nil {
			return scopes.Origin{}, false, through, short // the config of a submodule
		}
	case scopes.OriginPackages:
		// The inputs of another flake have other names.
		if o.Input == scopes.OtherNixpkgs || s.doc.state.FlakeOf(c.path).Dir != s.doc.state.FlakeOf(q.target).Dir {
			return scopes.Origin{}, false, through, short
		}
	case scopes.OriginPath, scopes.OriginData:
	case scopes.OriginValue, scopes.OriginUnknown:
		return scopes.Origin{}, inside, through, short
	default:
		return scopes.Origin{}, false, through, short
	}
	return o.Abroad(filepath.Dir(c.path)), false, through, short
}

// read returns a file of the workspace, or nil if it is gone.
func (s *passedSearch) read(path string) *callerFile {
	in, known := s.files[path]
	if known {
		return in
	}
	if doc := s.doc.snap.Open[path]; doc != nil {
		in = &callerFile{path: path, file: doc.File}
	} else if content, err := vfs.ReadRegular(path); err == nil {
		in = &callerFile{path: path, file: facts.NewFile(content).In(s.doc.snap.Dialect)}
	}
	if in != nil {
		in.mentions, in.calls = mentionsOf(path, in.file.Content()), map[string][]call{}
	}
	s.files[path] = in
	return in
}

// callersOf returns the calls of target.
func (s *passedSearch) callersOf(target string) callerList {
	kept := &s.h.passed
	kept.mu.Lock()
	version := kept.follow(s.doc.snap, s.h.own.places.Load())
	list, known := kept.callers[target]
	kept.mu.Unlock()
	if known {
		return list
	}
	list = s.findCallers(target)
	if s.ctx.Err() == nil {
		kept.mu.Lock()
		defer kept.mu.Unlock()
		if kept.version == version {
			kept.callers[target] = list
		}
	}
	return list
}

func (s *passedSearch) findCallers(target string) callerList {
	root := s.doc.state.Root
	switch base := filepath.Base(target); {
	case s.doc.state.IsFlake(target):
		return callerList{}
	case filepath.Dir(target) == root && (base == "default.nix" || base == "shell.nix"):
		return callerList{} // the command line can pass arguments by name
	}
	need := mentionNeedOf(target, root)
	paths, ok := s.filesWith(need.mayBeIn)
	if !ok {
		return callerList{}
	}
	list := callerList{known: true}
	for _, path := range paths {
		if s.ctx.Err() != nil {
			return callerList{}
		}
		in := s.callersIn(path, target)
		if !in.known {
			return callerList{}
		}
		list.calls = append(list.calls, in.calls...)
	}
	return list
}

// callersIn returns the calls of target in one file. What a closed file has is kept
// until something changes on disk.
func (s *passedSearch) callersIn(path, target string) callerList {
	if s.doc.snap.Open[path] != nil {
		return s.readCallers(path, target)
	}
	kept, question := &s.h.passed, closedCaller{path, target}
	kept.mu.Lock()
	kept.follow(s.doc.snap, s.h.own.places.Load())
	from := kept.from
	list, known := kept.closed[question]
	kept.mu.Unlock()
	if known {
		return list
	}
	list = s.readCallers(path, target)
	if s.ctx.Err() == nil {
		kept.mu.Lock()
		defer kept.mu.Unlock()
		if kept.from == from {
			kept.closed[question] = list
		}
	}
	return list
}

func (s *passedSearch) readCallers(path, target string) callerList {
	list := callerList{known: true}
	in := s.read(path)
	if in == nil {
		return list
	}
	count, listed, built := in.mentions.of(target)
	if path == target {
		listed, built = notListed, nil // a file that loads whole folders leaves itself out
	}
	if count == 0 && listed == notListed && len(built) == 0 {
		return list
	}
	calls, ok := s.callsIn(path, in, target)
	if !ok {
		return callerList{}
	}
	names, err := in.file.Scopes(s.ctx)
	if err != nil {
		return callerList{}
	}
	for i, c := range calls {
		known := knownCall{path: path, index: i, packaged: c.packaged}
		for _, argument := range c.arguments {
			names, all := names.ArgumentNames(argument)
			known.sets = append(known.sets, passedSet{names, all})
		}
		list.calls = append(list.calls, known)
	}
	return list
}

func (s *passedSearch) callsIn(path string, in *callerFile, target string) ([]call, bool) {
	tree, err := in.file.Tree(s.ctx)
	if err != nil {
		return nil, false
	}
	names, err := in.file.Scopes(s.ctx)
	if err != nil {
		return nil, false
	}
	count, listed, built := in.mentions.of(target)
	if path == target {
		listed, built = notListed, nil // a file that loads whole folders leaves itself out
	}
	t := s.tracer(in, names, tree, target)
	calls, ok := t.callsOf(path, target, count, in.pathLiterals(tree))
	if ok && (listed != notListed || len(built) > 0) {
		var more []call
		more, ok = t.builtCalls(built, listed)
		calls = append(calls, more...)
	}
	if ok {
		if calls == nil {
			calls = []call{}
		}
		in.calls[target] = calls
	}
	return calls, ok
}

// filesWith returns the Nix files of the workspace whose words may turn out to be
// enough, and the open ones. It is not ok if there are too many to read.
func (s *passedSearch) filesWith(may func(symbols.Words) bool) (paths []string, ok bool) {
	paths = slices.DeleteFunc(s.savedWith(may), func(path string) bool { return s.doc.snap.Open[path] != nil })
	if len(paths) > maxMentions {
		return nil, false
	}
	paths = append(paths, s.openPaths()...)
	slices.Sort(paths)
	return paths, true
}

// savedWith returns the Nix files of the workspace whose words on disk may be enough.
func (s *passedSearch) savedWith(may func(symbols.Words) bool) (paths []string) {
	files := s.doc.state.Files
	stamps := s.h.symbols.names.Reject(files, func(_ string, words symbols.Words) bool { return may(words) })
	for i, path := range files {
		if stamps[i] == 0 && filepath.Ext(path) == ".nix" {
			paths = append(paths, path)
		}
	}
	return paths
}

// openPaths returns the open Nix files that belong to the workspace, and the one with the
// question.
func (s *passedSearch) openPaths() (paths []string) {
	for path := range s.doc.snap.Open {
		if _, inside := s.doc.state.Rel(path); (inside || path == s.doc.path) && filepath.Ext(path) == ".nix" {
			paths = append(paths, path)
		}
	}
	return paths
}

// overridden reports whether some code may override the argument name of a package.
func (s *passedSearch) overridden(name string) bool {
	kept := &s.h.passed
	kept.mu.Lock()
	version := kept.follow(s.doc.snap, s.h.own.places.Load())
	found, known := kept.overrides[name]
	kept.mu.Unlock()
	if known {
		return found
	}
	word, override := symbols.NameWord(name), symbols.NameWord("override")
	paths, ok := s.filesWith(func(words symbols.Words) bool { return words.Has(word) && words.Has(override) })
	found = !ok || slices.ContainsFunc(paths, func(path string) bool {
		in := s.read(path)
		return in != nil && rename.Overrides(in.file.Content(), name) && s.overrides(in, name)
	})
	if s.ctx.Err() == nil {
		kept.mu.Lock()
		defer kept.mu.Unlock()
		if kept.version == version {
			kept.overrides[name] = found
		}
	}
	return found
}

// overrides reports whether a call of an override in the file may have name in its
// argument.
func (s *passedSearch) overrides(in *callerFile, name string) bool {
	tree, err := in.file.Tree(s.ctx)
	if err != nil {
		return true
	}
	names, err := in.file.Scopes(s.ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(tree.Selections("override"), func(n syntax.Node) bool {
		n = outOfParens(n)
		function, argument, ok := syntax.Application(n.Parent())
		if !ok || function != n {
			return true
		}
		argument = syntax.Unwrap(argument)
		if argument.Kind() == "function_expression" {
			argument = argument.ChildByFieldName("body") // of the arguments before
		}
		return s.mayHave(in, names, argument, name)
	})
}

// mayHave reports whether the set that expr is may have name. If expr is a parameter,
// the callers of the file say so.
func (s *passedSearch) mayHave(in *callerFile, names *scopes.File, expr syntax.Node, name string) bool {
	if has, all := names.ArgumentNames(expr); all {
		return slices.Contains(has, name)
	}
	p, ok := names.ParameterOf(expr)
	if !ok {
		return true
	}
	list := s.callersOf(in.path)
	return !list.known || len(list.calls) == 0 || slices.ContainsFunc(list.calls, func(c knownCall) bool {
		from, calls, names := s.callsOf(c, in.path)
		if from == nil || p.Args >= len(calls[c.index].arguments) {
			return true
		}
		has, all := names.ArgumentNames(calls[c.index].arguments[p.Args], p.Path...)
		return !all || slices.Contains(has, name)
	})
}

// callsOf returns the file of c and all calls of target in it. The file is nil if it
// changed a moment ago.
func (s *passedSearch) callsOf(c knownCall, target string) (*callerFile, []call, *scopes.File) {
	in := s.read(c.path)
	if in == nil {
		return nil, nil, nil
	}
	names, err := in.file.Scopes(s.ctx)
	calls := in.calls[target]
	if err == nil && calls == nil {
		calls, _ = s.callsIn(c.path, in, target)
	}
	if err != nil || c.index >= len(calls) {
		return nil, nil, nil
	}
	return in, calls, names
}

// follow drops what the changes since the last call may have made wrong, and returns the
// version of the rest. k.mu is held.
func (k *passedArguments) follow(snap *Snapshot, places any) uint64 {
	if from := (passedFrom{k.indexed.Load(), snap.Disk, places}); k.answers == nil || k.from != from {
		k.from = from
		k.version++
		k.clear()
		k.open = openFiles(snap)
		return k.version
	}
	for path, doc := range snap.Open {
		before, known := k.open[path]
		if known && before.file == weak.Make(doc.File) {
			continue
		}
		now := openFileOf(doc.File)
		k.edited(path, doc.File, !known || before.overrides || now.overrides)
		k.open[path] = now
	}
	if len(k.open) > len(snap.Open) {
		// What the closed ones say on disk may be anything.
		k.version++
		k.clear()
		maps.DeleteFunc(k.open, func(path string, _ openFile) bool { return snap.Open[path] == nil })
	}
	return k.version
}

func (k *passedArguments) clear() {
	k.callers, k.answers, k.overrides = map[string]callerList{}, map[passedQuestion]passedAnswer{}, map[string]bool{}
	k.closed, k.places = map[closedCaller]callerList{}, map[passedQuestion]passedPlace{}
}

func openFiles(snap *Snapshot) map[string]openFile {
	open := make(map[string]openFile, len(snap.Open))
	for path, doc := range snap.Open {
		open[path] = openFileOf(doc.File)
	}
	return open
}

// edited drops what depends on an open file. overrides says that it has or had an
// override of a package.
func (k *passedArguments) edited(path string, now *facts.File, overrides bool) {
	k.version++
	says := mentionsOf(path, now.Content())
	changed := map[string]bool{}
	for target, list := range k.callers {
		calls := slices.ContainsFunc(list.calls, func(c knownCall) bool { return c.path == path })
		if count, listed, built := says.of(target); calls || count > 0 || listed != notListed || len(built) > 0 || !list.known {
			changed[target] = true
			delete(k.callers, target)
		}
	}
	if overrides {
		clear(k.overrides)
	}
	stale := func(overridable bool, through []string) bool {
		return overrides && overridable || slices.ContainsFunc(through, func(target string) bool { return changed[target] })
	}
	maps.DeleteFunc(k.answers, func(_ passedQuestion, a passedAnswer) bool { return stale(a.overridable, a.through) })
	maps.DeleteFunc(k.places, func(_ passedQuestion, p passedPlace) bool {
		return stale(p.overridable, p.through) || slices.Contains(p.reads, path)
	})
}
