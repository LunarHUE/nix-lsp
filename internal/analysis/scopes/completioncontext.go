package scopes

import (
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

	start, end := wordAt(content, off)
	partial := string(content[start:off])
	replace := syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
	c := scanCursor(content[:start])
	switch {
	case c.after("."):
		if c.frame.naming() {
			path, ok := c.frame.fullPath()
			if !ok || len(c.frame.attr) == 0 || c.frame.kind == frameLet {
				return CompletionContext{}, false
			}
			return optionContext(path, partial, replace)
		}
		chain, ok := c.chain(len(c.tokens) - 2)
		if !ok {
			return CompletionContext{}, false
		}
		return classifyBase(chain[0], chain[1:], partial, replace)

	case partial == "" && c.after("{") && c.frame.kind == frameSet:
		// An empty set that is the value of an option offers the option's children.
		cctx, _ := optionContext(c.frame.path, "", replace)
		return cctx, c.frame.pathOK && len(cctx.Prefix) > 0
	}
	return bareCompletion(file, tree, pos, partial, replace)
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
