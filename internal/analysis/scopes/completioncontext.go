package scopes

import (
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
	// WithPkgsName completes a bare nixpkgs attribute name under `with pkgs;`.
	WithPkgsName
	// LocalName completes a lexically visible binding name.
	LocalName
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
)

// String returns a stable label for a completion kind, used in tests.
func (k CompletionKind) String() string {
	switch k {
	case OptionPath:
		return "OptionPath"
	case PkgAttr:
		return "PkgAttr"
	case WithPkgsName:
		return "WithPkgsName"
	case LocalName:
		return "LocalName"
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
	default:
		return "None"
	}
}

// CompletionContext describes the completion applicable at a position.
type CompletionContext struct {
	// Kind is which completion applies.
	Kind CompletionKind
	// Prefix holds the completed segments before the one being typed. For
	// OptionPath it is the option path so far (leading "config" stripped); for
	// PkgAttr it is the segments after `pkgs`. It is nil for the bare-name kinds.
	Prefix []string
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
	// Taken holds the names that the set already defines at this path.
	Taken map[string]bool
	// Bindings and Names are the candidates of a ScopeName and a SetName.
	Bindings []*Binding
	Names    []string
}

// CompletionContextAt classifies the completion applicable at pos in a
// possibly mid-edit file. It returns ok=false in strings and comments (outside
// interpolations), on dynamic attribute paths, and anywhere no completion
// applies.
func CompletionContextAt(file *File, tree *syntax.Tree, pos syntax.Position) (CompletionContext, bool) {
	if tree == nil {
		return CompletionContext{}, false
	}
	content := tree.Content()
	off := tree.OffsetAt(pos)
	if c := scanCursor(content[:off]); c.inComment {
		return CompletionContext{}, false
	} else if c.inString() {
		return valueStringContext(tree, content, off, c.frame)
	}

	if start, ok := pathStart(content[:off]); ok {
		return pathContext(tree, content, start, off)
	}

	start, end := wordAt(content, off)
	partial := string(content[start:off])
	replace := syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
	c := scanCursor(content[:start])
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
			return cctx, ok
		}
		var cctx CompletionContext
		chain, ok := c.chain(len(c.tokens) - 2)
		if ok {
			cctx, ok = classifyBase(chain[0], chain[1:], partial, replace)
		}
		if !ok || cctx.Kind == PkgAttr && len(cctx.Prefix) > 0 && cctx.Prefix[0] == "lib" {
			if path, ok := libPrefix(file, tree, content, start, end, c.frame); ok {
				return CompletionContext{Kind: LibAttr, Prefix: path, Partial: partial, Replace: replace}, true
			}
		}
		return cctx, ok

	case c.frame.kind == frameSet && c.frame.naming() && (c.after("{") || c.after(";")):
		return attrNameContext(content[end:], partial, replace, c.frame)
	}
	return bareCompletion(file, tree, pos, partial, replace)
}

// attrNameContext classifies the start of a binding in the set f, where only a new
// attribute name can go. after is the text right of the word.
func attrNameContext(after []byte, partial string, replace syntax.Range, f *frame) (CompletionContext, bool) {
	names, formals := namesAfter(after, false)
	if formals || !f.module.ok {
		return CompletionContext{}, false
	}
	cctx, _ := optionContext(f.module.path, partial, replace)
	cctx.NeedsModule = true
	cctx.Taken = takenBelow(nil, f.taken, names)
	// The top level has too many groups to list before anything is typed.
	return cctx, len(cctx.Prefix) > 0 || partial != ""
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
			file = AnalyzeIn(file.Dialect, best)
			tree = best
		}
	}

	if !c.frame.from {
		cctx.Kind = ScopeName
		cctx.Bindings = inheritable(file, tree.PositionAt(start), c.frame)
		return cctx, true
	}
	source := inheritSource(tree, start)
	if path, ok := file.LibPath(source); ok {
		cctx.Kind, cctx.Prefix = LibAttr, path
		return cctx, true
	}
	return sourceContext(cctx, file.Origin(source))
}

// libPrefix returns the path below nixpkgs' lib that the word from start to end is
// selected from. f is the frame around the word.
func libPrefix(file *File, tree *syntax.Tree, content []byte, start, end int, f *frame) ([]string, bool) {
	if file == nil {
		return nil, false
	}
	// Without a word, the select would take the next name in the file.
	word := string(content[start:end])
	best, fewest := tree, tree.ErrorCount()
	if word == "" {
		word, best = "x", nil
	}
	content = syntax.Around(content, start)
	ending := ""
	if f.kind == frameSet || f.kind == frameLet {
		ending = ";"
	}
	c := scanCursor(content[:start])
	for _, rest := range []string{string(content[end:]), ";" + string(content[end:]), ending + c.closers()} {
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
		return nil, false
	}
	if best != tree {
		file = AnalyzeIn(file.Dialect, best)
	}
	name, ok := file.LibraryNameAt(best, best.PositionAt(start))
	if !ok || !name.Lib {
		return nil, false
	}
	return name.Path[:len(name.Path)-1], true
}

// sourceContext completes the attributes of o, the source of an inherit. A source
// this package does not know offers nothing.
func sourceContext(cctx CompletionContext, o Origin) (CompletionContext, bool) {
	cctx.Prefix = o.Rest
	switch {
	case o.Kind == OriginPackages:
		cctx.Kind = PkgAttr
	case o.Kind == OriginConfig:
		cctx.Kind = OptionPath
	case o.Kind == OriginGlobal && o.Name == "builtins":
		cctx.Kind = BuiltinAttr
	case isSet(o):
		cctx.Kind = SetName
		cctx.Names = o.names()
	default:
		return CompletionContext{}, false
	}
	return cctx, true
}

// names lists the attributes of a set in source order, without duplicates.
func (o Origin) names() []string {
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
// binding's path and Partial the text typed so far. Replace reaches the closing
// quote only across characters a plain value may hold. With the quote still
// open, it ends at the cursor.
func valueStringContext(tree *syntax.Tree, content []byte, off int, f *frame) (CompletionContext, bool) {
	cctx, _ := optionContext(f.path, string(content[f.text:off]), syntax.Range{})
	if !f.literal || !f.direct || !f.pathOK || len(cctx.Prefix) == 0 {
		return CompletionContext{}, false
	}
	end := off
	for end < len(content) && (isIdentContinue(content[end]) || strings.IndexByte(" .:/+@,%", content[end]) >= 0) {
		end++
	}
	if end == len(content) || content[end] != '"' {
		end = off
	}
	cctx.Kind = ValueString
	cctx.Replace = syntax.Range{Start: tree.PositionAt(f.text), End: tree.PositionAt(end)}
	return cctx, true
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

// bareCompletion classifies a bare identifier (no preceding dot) in expression
// position: a `with pkgs;`-supplied name or an ordinary visible-binding name.
// With no identifier at all it can still classify an empty with-pkgs list slot.
func bareCompletion(file *File, tree *syntax.Tree, pos syntax.Position, partial string, replace syntax.Range) (CompletionContext, bool) {
	node := deepestTouching(tree, pos)
	if node.IsZero() {
		return CompletionContext{}, false
	}

	// Locate the variable_expression this identifier is a use of, if any.
	varExpr := node
	if varExpr.Kind() == "identifier" {
		varExpr = varExpr.Parent()
	}
	if varExpr.Kind() != "variable_expression" {
		// Without an identifier only an empty slot inside a list still takes a
		// with-pkgs completion.
		if partial == "" && enclosingWithPkgs(node, pos) && inListPosition(node) {
			return CompletionContext{Kind: WithPkgsName, Partial: "", Replace: replace}, true
		}
		return CompletionContext{}, false
	}

	// A name that resolves lexically or to a builtin is never a nixpkgs attr; it
	// is a local name. Resolve from the token start so an end-of-token cursor
	// still finds the reference (half-open ranges exclude the end).
	resolvedLocal := false
	if file != nil {
		if ref := file.ReferenceAt(varExpr.Range().Start); ref != nil && ref.Target != nil {
			resolvedLocal = true
		}
	}
	if !resolvedLocal && enclosingWithPkgs(varExpr, pos) {
		return CompletionContext{Kind: WithPkgsName, Partial: partial, Replace: replace}, true
	}
	return CompletionContext{Kind: LocalName, Partial: partial, Replace: replace}, true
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

// deepestTouching returns the deepest named node touching pos, preferring a node
// that strictly contains pos over one that merely ends at it.
func deepestTouching(tree *syntax.Tree, pos syntax.Position) syntax.Node {
	node := tree.Root()
	if node.IsZero() {
		return syntax.Node{}
	}
	for i := 0; i < maxUnwrap*maxUnwrap; i++ {
		var contain, endAt syntax.Node
		for _, child := range node.NamedChildrenWithComments() {
			r := child.Range()
			if positionLess(pos, r.Start) || positionLess(r.End, pos) {
				continue // pos is outside [start, end]
			}
			if positionLess(pos, r.End) {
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

// enclosingWithPkgs reports whether some `with` enclosing node has the bare
// identifier `pkgs` as its subject, with pos on the body side (not the subject).
func enclosingWithPkgs(node syntax.Node, pos syntax.Position) bool {
	for anc := node.Parent(); !anc.IsZero(); anc = anc.Parent() {
		if anc.Kind() != "with_expression" {
			continue
		}
		env := anc.ChildByFieldName("environment")
		if env.IsZero() || rangeContains(env.Range(), pos) {
			continue
		}
		if env.Kind() == "variable_expression" && env.Text() == "pkgs" {
			return true
		}
	}
	return false
}

// inListPosition reports whether node is (or is inside) a list expression, the
// only empty slot where a bare, empty completion is offered.
func inListPosition(node syntax.Node) bool {
	for n := node; !n.IsZero(); n = n.Parent() {
		if n.Kind() == "list_expression" {
			return true
		}
	}
	return false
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
