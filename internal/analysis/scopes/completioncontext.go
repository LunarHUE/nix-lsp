package scopes

import (
	"bytes"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// completioncontext.go classifies what kind of completion applies at a cursor.
// Paths and strings are read by scanCursor from the text left of the cursor.
// Only bare names consult the tree, for the scopes and `with` around them.

// CompletionKind classifies what should be completed at a position.
type CompletionKind int

const (
	// CompletionNone is the zero value; it never accompanies ok=true.
	CompletionNone CompletionKind = iota
	// OptionPath completes a NixOS option attribute path (config stripped).
	OptionPath
	// PkgAttr completes an attribute of the nixpkgs package set.
	PkgAttr
	// BareName completes a name without a dot before it: one of Bindings, one from
	// Withs, or a value of the option at Prefix when there is one.
	BareName
	// ValueString completes inside the string value of an option binding (an
	// enum option's legal members). Prefix carries the option path, Partial the
	// string content typed before the cursor, and Replace the content span inside
	// the quotes.
	ValueString
	// BuiltinAttr completes an attribute of `builtins`.
	BuiltinAttr
	// ScopeName completes a name of the enclosing scope in `inherit name;`. The
	// names are in Bindings.
	ScopeName
	// SetName completes an attribute of a set written in this file, in
	// `inherit (set) name;`. The names are in Names.
	SetName
	// PathEntry completes a file or directory name in a path literal. Prefix holds
	// one element, the directory as typed, such as "./modules/".
	PathEntry
	// LibAttr completes an attribute of nixpkgs' lib. Prefix is the path below it.
	LibAttr
	// DataKey completes a key of the JSON or TOML file that Import is from.
	DataKey
)

// String returns a stable label for a completion kind, used in tests.
func (k CompletionKind) String() string {
	switch k {
	case OptionPath:
		return "OptionPath"
	case PkgAttr:
		return "PkgAttr"
	case BareName:
		return "BareName"
	case ValueString:
		return "ValueString"
	case BuiltinAttr:
		return "BuiltinAttr"
	case ScopeName:
		return "ScopeName"
	case SetName:
		return "SetName"
	case PathEntry:
		return "PathEntry"
	case LibAttr:
		return "LibAttr"
	case DataKey:
		return "DataKey"
	default:
		return "None"
	}
}

// CompletionContext describes the completion applicable at a position.
type CompletionContext struct {
	// Kind is which completion applies.
	Kind CompletionKind
	// Prefix holds the completed segments before the one being typed. For
	// OptionPath it is the option path so far (leading "config" stripped), where
	// ListElement stands for an element of a list; for PkgAttr it is the segments
	// after `pkgs`.
	Prefix []string
	// Input is the Origin.Input of the package set of a PkgAttr.
	Input string
	// Partial is the partially typed segment under/before the cursor, "" right
	// after a dot.
	Partial string
	// Replace is the range the completion item should replace: the partial
	// segment, or a zero-width range at the cursor when Partial is "".
	Replace syntax.Range
	// NeedsModule is set for an OptionPath where nothing but the enclosing sets
	// suggests an option. It applies only when the file is a module, which
	// CompletionTrees helps to decide.
	NeedsModule bool
	// Home is set for an OptionPath in a module of homeManagerConfiguration.
	Home bool
	// Submodule is set where Prefix starts at the option that a submodule belongs to,
	// which OptionModuleAt helps to find.
	Submodule bool
	// Taken holds the names that the set already defines at this path.
	Taken map[string]bool
	// Bindings are the candidates of a ScopeName or BareName, and Names those of a
	// SetName. When its set comes from another file, Import says which. When a caller
	// passes it, Passed says what it is there.
	Bindings []*Binding
	Names    []string
	Import   Origin
	Passed   *Parameter
	// Withs holds the known sets that a `with` brings in at a BareName, innermost
	// first.
	Withs []WithSet
}

// WithSet is a set whose names a `with` brings in: the part at Path of lib, of the
// package set or, for OriginGlobal, all of builtins. An OriginValue has Names, and an
// OriginImport is Import.
type WithSet struct {
	Kind   OriginKind
	Path   []string
	Input  string // see Origin.Input
	Names  []string
	Import Origin
}

// CompletionContextAt classifies the completion applicable at pos in a
// possibly mid-edit file. It returns ok=false in strings and comments (outside
// interpolations), on dynamic attribute paths, and anywhere no completion
// applies.
func CompletionContextAt(file *File, tree *syntax.Tree, pos syntax.Position) (CompletionContext, bool) {
	return CompletionPlaceAt(tree, pos).Context(file)
}

// CompletionPlace is a cursor in a possibly mid-edit file, with what encloses it.
type CompletionPlace struct {
	tree    *syntax.Tree
	content []byte
	// off is the cursor, and start and end are the word around it.
	off, start, end int
	// c is at start, or at off in a string or comment.
	c cursor
}

// CompletionPlaceAt reads the file up to pos.
func CompletionPlaceAt(tree *syntax.Tree, pos syntax.Position) *CompletionPlace {
	if tree == nil {
		return &CompletionPlace{}
	}
	p := &CompletionPlace{tree: tree, content: tree.Content(), off: tree.OffsetAt(pos)}
	p.start, p.end = wordAt(p.content, p.off)
	// A word without a quote cannot open or close a string or comment, so the text
	// before it tells whether it is in one.
	if bytes.IndexByte(p.content[p.start:p.off], '\'') >= 0 {
		if p.c = scanCursor(p.content[:p.off]); p.c.inComment || p.c.inString() {
			return p
		}
	}
	p.c = scanCursor(p.content[:p.start])
	return p
}

// Context is CompletionContextAt for the place.
func (p *CompletionPlace) Context(file *File) (CompletionContext, bool) {
	tree, content, off := p.tree, p.content, p.off
	if tree == nil || p.c.inComment {
		return CompletionContext{}, false
	}
	if p.c.inString() {
		return valueStringContext(tree, content, off, p.c.frame)
	}

	if start, ok := pathStart(content[:off]); ok {
		return pathContext(tree, content, start, off)
	}

	start, end := p.start, p.end
	partial := string(content[start:off])
	replace := syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
	c := p.c
	switch {
	case c.frame.inherit:
		return inheritContext(file, tree, content, start, end, partial, replace, &c)

	case c.after("."):
		if c.frame.naming() {
			path, ok := c.frame.fullPath()
			if m := c.frame.module; m.ok {
				path = append(slices.Clip(m.path), c.frame.attr...)
			}
			if !ok || len(c.frame.attr) == 0 || c.frame.kind == frameLet {
				return CompletionContext{}, false
			}
			cctx, ok := optionContext(path, partial, replace)
			after, _ := namesAfter(content[end:], false)
			cctx.Taken = takenBelow(c.frame.attr, c.frame.taken, after)
			cctx.Home = c.frame.module.host == hostHome
			cctx.Submodule = c.frame.module.host == hostSubmodule
			return cctx, ok
		}
		var cctx CompletionContext
		chain, ok := c.chain(len(c.tokens) - 2)
		if ok {
			cctx, ok = classifyBase(chain[0], chain[1:], partial, replace)
		}
		if !ok || cctx.Kind == PkgAttr && len(cctx.Prefix) > 0 && cctx.Prefix[0] == "lib" {
			if found, known := selectedContext(file, tree, content, start, end, c.frame); known {
				found.Partial, found.Replace = partial, replace
				return found, true
			}
		}
		return cctx, ok

	case c.frame.kind == frameSet && c.frame.naming() && (c.after("{") || c.after(";")):
		return attrNameContext(content[end:], partial, replace, c.frame)
	}
	return bareCompletion(file, tree, content, start, end, partial, replace, c.frame)
}

// attrNameContext classifies the start of a binding in the set f, where only a new
// attribute name can go. after is the text right of the word.
func attrNameContext(after []byte, partial string, replace syntax.Range, f *frame) (CompletionContext, bool) {
	names, formals := namesAfter(after, false)
	if formals || !f.module.ok {
		return CompletionContext{}, false
	}
	cctx, _ := optionContext(f.module.path, partial, replace)
	inline := f.module.host != hostNone
	cctx.NeedsModule = !inline
	cctx.Home = f.module.host == hostHome
	cctx.Submodule = f.module.host == hostSubmodule
	cctx.Taken = takenBelow(nil, f.taken, names)
	// The top level has too many groups to list before anything is typed. In a
	// flake.nix nothing else tells that options go here.
	return cctx, len(cctx.Prefix) > 0 || partial != "" || inline
}

// inheritContext classifies a name in `inherit a b;` or `inherit (source) a b;`.
// A name listed or defined elsewhere in the same set cannot be inherited too.
func inheritContext(file *File, tree *syntax.Tree, content []byte, start, end int, partial string, replace syntax.Range, c *cursor) (CompletionContext, bool) {
	if c.after(".") || file == nil {
		return CompletionContext{}, false
	}
	after, _ := namesAfter(content[end:], true)
	cctx := CompletionContext{
		Partial: partial,
		Replace: replace,
		Taken:   takenBelow(nil, c.frame.taken, after),
	}

	// The statement needs a name and a ';' to parse. Both only join the text the
	// analysis reads, and nothing left of the word moves.
	if tree.Root().HasError() {
		text := string(content[start:end])
		if text == "" {
			text = "x"
		}
		if next := syntax.Lex(content[end:]); len(next) == 0 || content[end+next[0].Start] != ';' {
			text += ";"
		}
		best, fewest := tree, tree.ErrorCount()
		for candidate := range completionTrees(tree, content, start, end, text) {
			if n := candidate.ErrorCount(); n < fewest {
				best, fewest = candidate, n
			}
			if fewest == 0 {
				break
			}
		}
		if best != tree {
			file = AnalyzeIn(file.Dialect, best).WithPassed(file.passed).WithInputs(file.inputs)
			tree = best
		}
	}

	if !c.frame.from {
		cctx.Kind = ScopeName
		cctx.Bindings = inheritable(file, tree.PositionAt(start), c.frame)
		return cctx, true
	}
	return sourceContext(cctx, file, inheritSource(tree, start))
}

// selectedContext classifies the word from start to end by where the value it is
// selected from comes from. f is the frame around the word.
func selectedContext(file *File, tree *syntax.Tree, content []byte, start, end int, f *frame) (CompletionContext, bool) {
	file, tree = repaired(file, tree, content, start, end, f)
	if file == nil {
		return CompletionContext{}, false
	}
	name, ok := NameAt(tree, tree.PositionAt(start))
	if !ok || len(name.Path) == 0 {
		return CompletionContext{}, false
	}
	return sourceContext(CompletionContext{}, file, name.Base, name.Path[:len(name.Path)-1]...)
}

// repaired returns the file and tree to judge the word from start to end by, which
// is a name in an expression in the frame f. A half-typed file is parsed again
// without what the word cannot use, and with a name when there is no word yet.
func repaired(file *File, tree *syntax.Tree, content []byte, start, end int, f *frame) (*File, *syntax.Tree) {
	if file == nil {
		return nil, nil
	}
	// Without a word, the expression would take the next name in the file.
	word := string(content[start:end])
	best, fewest := tree, tree.ErrorCount()
	if word == "" {
		word, best = "x", nil
	}
	if best != nil && fewest == 0 {
		return file, tree
	}
	content = syntax.Around(content, start)
	ending := ""
	if f.kind == frameSet || f.kind == frameLet {
		ending = ";"
	}
	c := scanCursor(content[:start])
	after, closed := string(content[end:]), ending+c.closers()
	tries := []string{after, ";" + after, closed, " else x" + closed, " then x else x" + closed}
	// Each try costs a parse, and a missing semicolon is the usual fault.
	if next := strings.TrimLeft(after, " \t\r\n"); ending != "" && next != "" && !strings.ContainsRune(";)]}", rune(next[0])) {
		tries[0], tries[1] = tries[1], tries[0]
	}
	for _, rest := range tries {
		if best != nil && fewest == 0 {
			break
		}
		candidate, err := syntax.Parse([]byte(string(content[:start]) + word + rest))
		if err != nil {
			continue
		}
		if n := candidate.ErrorCount(); best == nil || n < fewest {
			best, fewest = candidate, n
		}
	}
	if best == nil {
		return nil, nil
	}
	if best != tree {
		file = AnalyzeIn(file.Dialect, best).WithPassed(file.passed).WithInputs(file.inputs)
	}
	return file, best
}

// sourceContext completes the attributes of path selected from base. A set that this
// package does not know offers nothing.
func sourceContext(cctx CompletionContext, file *File, base syntax.Node, path ...string) (CompletionContext, bool) {
	if lib, ok := file.LibPath(base, path...); ok {
		cctx.Kind, cctx.Prefix = LibAttr, lib
		return cctx, true
	}
	w := newWalker(file)
	o := w.finish(w.selectFrom(base, w.origin(base), path))
	cctx.Prefix = o.Rest
	switch {
	case o.Kind == OriginPackages:
		cctx.Kind, cctx.Input = PkgAttr, o.Input
	case o.Kind == OriginConfig:
		cctx.Kind = OptionPath
	case o.Kind == OriginGlobal && o.Name == "builtins":
		cctx.Kind = BuiltinAttr
	case isSet(o):
		cctx.Kind, cctx.Names = SetName, o.Names()
		return cctx, len(cctx.Names) > 0
	case o.Kind == OriginImport:
		cctx.Kind, cctx.Prefix, cctx.Import = SetName, nil, o
	case o.Kind == OriginData:
		cctx.Kind, cctx.Import = DataKey, o
	default:
		p, ok := file.ParameterAt(base, path...)
		if !ok || file.passed == nil {
			return CompletionContext{}, false
		}
		cctx.Kind, cctx.Passed = SetName, &p
	}
	return cctx, true
}

// Names lists the attributes of a set in source order, without duplicates.
func (o Origin) Names() []string {
	var names []string
	seen := map[string]bool{}
	add := func(segments []syntax.Node, i int) {
		if i >= len(segments) {
			return
		}
		if name, ok := syntax.StaticName(segments[i]); ok && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, entry := range o.set {
		if entry.node.Kind() == "binding" {
			add(entry.node.ChildByFieldName("attrpath").NamedChildren(), entry.depth)
			continue
		}
		attrs := entry.node.ChildByFieldName("attrs").NamedChildren()
		for i := range attrs {
			add(attrs, i)
		}
	}
	return names
}

// inheritSource returns the source expression of the innermost `inherit (source)`
// around offset.
func inheritSource(tree *syntax.Tree, offset int) syntax.Node {
	var source syntax.Node
	for node := tree.Root(); ; {
		if node.Kind() == "inherit_from" {
			source = node.ChildByFieldName("expression")
		}
		touching := node.ChildrenTouching(offset)
		if len(touching) == 0 {
			return source
		}
		node = touching[len(touching)-1]
	}
}

// inheritable returns the bindings that `inherit name;` in f can name. The names of
// a let or `rec` set are visible inside it, but an inherit reads the scope around.
func inheritable(file *File, pos syntax.Position, f *frame) []*Binding {
	scopes := visibleScopes(file, pos)
	if f.kind == frameLet || f.rec {
		i := slices.IndexFunc(scopes, func(s *Scope) bool { return s.Kind == ScopeLet || s.Kind == ScopeRecAttrs })
		if i >= 0 {
			scopes = slices.Delete(scopes, i, i+1)
		}
	}
	return bindingsOf(scopes)
}

// pathStart returns where the relative path that ends at the end of prefix starts.
func pathStart(prefix []byte) (int, bool) {
	start := len(prefix)
	for start > 0 && (isPathByte(prefix[start-1]) || prefix[start-1] == '/') {
		start--
	}
	text := string(prefix[start:])
	if !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "../") {
		return 0, false
	}
	// `./` alone is not a path yet. With one more character the lexer tells a path
	// from the end of a URI or of an interpolated path.
	tokens := syntax.Lex(append(slices.Clip(prefix), 'a'))
	last := tokens[len(tokens)-1]
	return start, last.Kind == syntax.TokenPath && last.Start == start
}

// pathContext classifies a cursor at off in the relative path starting at start.
func pathContext(tree *syntax.Tree, content []byte, start, off int) (CompletionContext, bool) {
	c := scanCursor(content[:start])
	if c.after(".") || c.frame.naming() || c.frame.inherit {
		return CompletionContext{}, false
	}
	name := start + strings.LastIndexByte(string(content[start:off]), '/') + 1
	end := off
	for end > name && end < len(content) && isPathByte(content[end]) {
		end++
	}
	return CompletionContext{
		Kind:    PathEntry,
		Prefix:  []string{string(content[start:name])},
		Partial: string(content[name:off]),
		Replace: syntax.Range{Start: tree.PositionAt(name), End: tree.PositionAt(end)},
	}, true
}

// IsPathName reports whether a path literal can hold name as one of its parts.
func IsPathName(name string) bool {
	for i := range len(name) {
		if !isPathByte(name[i]) {
			return false
		}
	}
	return name != ""
}

// isPathByte reports whether b may appear in a path literal between slashes.
func isPathByte(b byte) bool {
	return isIdentContinue(b) && b != '\'' || b == '.' || b == '+'
}

// FormalNameAt returns the range a formal name completed at pos replaces. It
// reports false where the text left of pos does not call for a formal name.
func FormalNameAt(tree *syntax.Tree, pos syntax.Position) (syntax.Range, bool) {
	content := tree.Content()
	off := tree.OffsetAt(pos)
	if scanCursor(content[:off]).inComment {
		return syntax.Range{}, false
	}
	start, end := wordAt(content, off)
	c := scanCursor(content[:start])
	if c.frame.kind != frameSet || !c.after("{") && !c.after(",") {
		return syntax.Range{}, false
	}
	return syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}, true
}

// wordAt returns the word that a completion at off replaces. Text right of the
// cursor belongs to it only when something is already typed.
func wordAt(content []byte, off int) (start, end int) {
	start, end = off, off
	for start > 0 && isIdentContinue(content[start-1]) {
		start--
	}
	for start < off && end < len(content) && isIdentContinue(content[end]) {
		end++
	}
	return start, end
}

// valueStringContext classifies a cursor inside a string that is a binding's
// whole value, so the server can offer that option's legal values. Prefix is the
// binding's path and Partial the text typed so far.
func valueStringContext(tree *syntax.Tree, content []byte, off int, f *frame) (CompletionContext, bool) {
	path, ok := f.path, f.direct && f.pathOK
	if f.module.value {
		path, ok = f.module.path, true
	}
	cctx, _ := optionContext(path, string(content[f.text:off]), syntax.Range{})
	if !ok || !f.literal || len(cctx.Prefix) == 0 {
		return CompletionContext{}, false
	}
	cctx.Kind = ValueString
	cctx.Submodule = f.module.host == hostSubmodule
	cctx.Replace = stringRange(tree, content, f.text, off)
	return cctx, true
}

// stringRange is what a value replaces in a string whose content begins at start, for
// a cursor at off. It reaches the closing quote only across characters a plain value may
// hold. With the quote still open, it ends at the cursor.
func stringRange(tree *syntax.Tree, content []byte, start, off int) syntax.Range {
	end := off
	for end < len(content) && (isIdentContinue(content[end]) || strings.IndexByte(" .:/+@,%", content[end]) >= 0) {
		end++
	}
	if end == len(content) || content[end] != '"' {
		end = off
	}
	return syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
}

// classifyBase turns a select/variable base name plus its completed segments into
// a package, option or builtin context. No other base is recognized.
func classifyBase(name string, segs []string, partial string, replace syntax.Range) (CompletionContext, bool) {
	switch name {
	case "pkgs":
		return CompletionContext{Kind: PkgAttr, Prefix: segs, Partial: partial, Replace: replace}, true
	case "config":
		return optionContext(segs, partial, replace)
	case "builtins":
		return CompletionContext{Kind: BuiltinAttr, Partial: partial, Replace: replace}, len(segs) == 0
	}
	return CompletionContext{}, false
}

// optionContext builds an OptionPath context, stripping a single leading
// "config" segment as the hover side does.
func optionContext(prefix []string, partial string, replace syntax.Range) (CompletionContext, bool) {
	if len(prefix) > 0 && prefix[0] == "config" {
		prefix = prefix[1:]
	}
	return CompletionContext{Kind: OptionPath, Prefix: prefix, Partial: partial, Replace: replace}, true
}

// bareCompletion classifies the word from start to end, which no dot precedes, in an
// expression in the frame f. Before anything is typed it only finds the value of an
// option.
func bareCompletion(file *File, tree *syntax.Tree, content []byte, start, end int, partial string, replace syntax.Range, f *frame) (CompletionContext, bool) {
	cctx := CompletionContext{Kind: BareName, Partial: partial, Replace: replace}
	if file == nil || f.naming() {
		return cctx, false
	}
	path, isValue := f.valueOf(content[end:])
	if isValue {
		cctx.Prefix = path
		cctx.Submodule = f.module.host == hostSubmodule
	}
	if partial == "" {
		return cctx, isValue
	}
	if file, tree = repaired(file, tree, content, start, end, f); file == nil {
		return cctx, isValue
	}
	pos := tree.PositionAt(start)
	ref := file.ReferenceAt(pos)
	if ref == nil {
		return cctx, false
	}
	cctx.Bindings = VisibleBindings(file, pos)
	for s := ref.Scope; s != nil; s = s.Parent {
		if s.Kind != ScopeWith {
			continue
		}
		set, ok := file.withSet(s.Env)
		known := func(other WithSet) bool {
			return set.Kind != OriginValue && set.Kind != OriginImport &&
				other.Kind == set.Kind && slices.Equal(other.Path, set.Path)
		}
		if ok && !slices.ContainsFunc(cctx.Withs, known) {
			cctx.Withs = append(cctx.Withs, set)
		}
	}
	return cctx, true
}

// withSet returns what the environment of a `with` is, when it is a known set.
func (f *File) withSet(env syntax.Node) (WithSet, bool) {
	if path, ok := f.LibPath(env); ok {
		return WithSet{Kind: OriginLib, Path: path}, true
	}
	if f.IsBuiltins(env) {
		return WithSet{Kind: OriginGlobal}, true
	}
	o := f.Origin(env)
	switch {
	case isSet(o):
		return WithSet{Kind: OriginValue, Names: o.Names()}, true
	case o.Kind == OriginImport && env.Text() != "pkgs":
		return WithSet{Kind: OriginImport, Import: o}, true
	}
	path, input, ok := f.packageSet(env)
	return WithSet{Kind: OriginPackages, Path: path, Input: input}, ok
}

// VisibleBindings returns the bindings lexically visible at pos, innermost scope
// first. Builtins are excluded (they are synthesized on demand and never enter a
// scope's binding list).
func VisibleBindings(file *File, pos syntax.Position) []*Binding {
	return bindingsOf(visibleScopes(file, pos))
}

// visibleScopes returns the scopes around pos, innermost first.
func visibleScopes(file *File, pos syntax.Position) []*Scope {
	if file == nil {
		return nil
	}
	var scopes []*Scope
	for _, s := range file.Scopes {
		if s.Kind == ScopeRoot {
			continue
		}
		// Inclusive at the end so a cursor at end-of-buffer (or end of a scope)
		// still sees that scope's bindings while mid-edit.
		if !positionLess(pos, s.Range.Start) && !positionLess(s.Range.End, pos) {
			scopes = append(scopes, s)
		}
	}
	// Innermost first: a scope nested inside another has a later start or, on a
	// shared start, an earlier end.
	sort.SliceStable(scopes, func(i, j int) bool {
		a, b := scopes[i].Range, scopes[j].Range
		if a.Start != b.Start {
			return positionLess(b.Start, a.Start)
		}
		return positionLess(a.End, b.End)
	})
	return scopes
}

func bindingsOf(scopes []*Scope) []*Binding {
	var bindings []*Binding
	for _, s := range scopes {
		bindings = append(bindings, s.Bindings...)
	}
	return bindings
}

// maxUnwrap bounds the loops that climb or descend a tree. Real nesting is shallow.
const maxUnwrap = 64

// deepestTouching returns the deepest named node touching pos, preferring a node
// that strictly contains pos over one that merely ends at it.
func deepestTouching(tree *syntax.Tree, pos syntax.Position) syntax.Node {
	node := tree.Root()
	if node.IsZero() {
		return syntax.Node{}
	}
	offset := tree.OffsetAt(pos)
	for i := 0; i < maxUnwrap*maxUnwrap; i++ {
		var contain, endAt syntax.Node
		for _, child := range node.ChildrenTouching(offset) {
			if offset < child.EndByte() {
				contain = child
			} else {
				endAt = child
			}
		}
		next := contain
		if next.IsZero() {
			next = endAt
		}
		if next.IsZero() {
			return node
		}
		node = next
	}
	return node
}

// isIdentContinue reports whether b may continue a Nix identifier segment.
func isIdentContinue(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '\'' || b == '-':
		return true
	default:
		return false
	}
}
