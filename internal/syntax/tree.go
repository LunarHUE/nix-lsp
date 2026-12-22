package syntax

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"unsafe"

	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// Severity classifies how serious a diagnostic is. Its zero value is
// SeverityError so diagnostics constructed without an explicit severity remain
// errors, matching the historical behavior of this package.
type Severity int

const (
	// SeverityError marks a problem that is almost certainly a mistake (syntax
	// errors, unresolved imports, duplicate or bad bindings).
	SeverityError Severity = iota
	// SeverityWarning marks a likely-but-not-certain problem (unused bindings,
	// flake files that exist but are not git-tracked).
	SeverityWarning
	// SeverityInformation marks an informational note.
	SeverityInformation
	// SeverityHint marks a subtle hint, typically rendered unobtrusively.
	SeverityHint
)

// Diagnostic is the syntax package's internal diagnostic shape. The LSP layer
// is responsible for converting it to protocol-specific diagnostics.
type Diagnostic struct {
	Message string
	Range   Range
	// Code is a stable, machine-readable identifier for the diagnostic kind
	// (e.g. "untracked-import"). An empty string means the diagnostic is
	// uncoded. Clients and code-action handlers key on it.
	Code     string
	Severity Severity
}

// Edit describes an edit for an incremental reparse. The current
// implementation accepts the shape but performs a full reparse.
type Edit struct {
	Range   Range
	NewText []byte
}

// Tree is a parsed Nix tree and the content it was parsed from. It never changes
// after parsing, so any number of goroutines may read it.
type Tree struct {
	*source
}

// source is the state shared by a tree and all of its nodes.
type source struct {
	content []byte
	lines   *textpos.Index
	nodes   []record
}

// Node is one node of a tree. It keeps the whole tree alive, so it stays valid
// however long it is held. source is nil only in the zero Node.
type Node struct {
	*source
	index int32
}

// Parse parses Nix source into a syntax tree with a background context, so the
// parse always runs to completion. Call sites on a cancellable compute path use
// ParseCtx instead, so a parse superseded by a newer edit can be abandoned
// mid-flight rather than burning CPU to completion.
func Parse(content []byte) (*Tree, error) {
	return ParseCtx(context.Background(), content)
}

// ParseCtx parses Nix source into a syntax tree, honoring ctx. If ctx is
// cancelled before the parse is done, tree-sitter halts and ParseCtx returns a
// wrapped context error (errors.Is(err, context.Canceled) holds). It never
// returns a partial tree as a success. Callers route the cancellation error to a
// quiet early-out, not a broken-file diagnostic. The tree keeps content, which
// must not change afterwards.
func ParseCtx(ctx context.Context, content []byte) (*Tree, error) {
	nodes, err := parseRecords(ctx, content)
	if err != nil {
		return nil, fmt.Errorf("parse nix: %w", err)
	}
	return &Tree{&source{content: content, lines: textpos.NewIndex(content), nodes: nodes}}, nil
}

// Reparse reparses content. Edits are accepted for API stability; this session
// intentionally keeps the implementation as a full reparse.
func Reparse(_ *Tree, _ []Edit, content []byte) (*Tree, error) {
	return Parse(content)
}

// Root returns the root syntax node.
func (t *Tree) Root() Node {
	if t == nil || t.source == nil {
		return Node{}
	}
	return Node{source: t.source}
}

// Content returns a copy of the parsed content.
func (t *Tree) Content() []byte {
	if t == nil {
		return nil
	}
	return cloneBytes(t.content)
}

// FaultKind says what is wrong at a Fault.
type FaultKind int

const (
	// FaultUnknown is an error the parser reported and nothing below explains.
	FaultUnknown FaultKind = iota
	// FaultMissingNode is syntax the grammar demanded, such as the value in
	// `{ x = ; }`. Name is the node kind.
	FaultMissingNode
	// FaultMissingToken is a closing token that was never typed. Name is the token.
	FaultMissingToken
	// FaultMissingSemicolon is a binding that looks unterminated. A ';' belongs at
	// Anchor. Name is the start of the next binding, when there is one.
	FaultMissingSemicolon
	// FaultNoValue is an attribute name with nothing after it. Name is the name.
	FaultNoValue
	// FaultUnclosed is an opening delimiter with nothing after it. Name is the
	// delimiter.
	FaultUnclosed
)

// Fault is one syntax error, as byte offsets into the tree's content.
type Fault struct {
	Kind FaultKind
	// Anchor is the end of the last token before a missing ';', comments skipped.
	Anchor int
	// Start and End delimit the text the diagnostic marks.
	Start, End int
	Name       string
	// covers is where the misread text after a missing ';' ends. Another
	// unexplained error up to there has the same cause.
	covers int
}

// Faults returns the tree's syntax errors in document order of their nodes. A
// tree without errors costs nothing.
func (t *Tree) Faults() []Fault {
	if t == nil || !t.Root().HasError() {
		return nil
	}
	tokens := newTokenIndex(t.content)
	var faults []Fault
	t.Walk(func(node Node) bool {
		if !node.HasError() {
			return false
		}
		if node.IsMissing() {
			faults = append(faults, Fault{Kind: FaultMissingNode, Start: node.StartByte(), End: node.EndByte(), Name: node.Kind()})
			return true
		}
		if !node.HasError() {
			return false
		}
		if node.Kind() == "ERROR" {
			faults = append(faults, tokens.classify(node))
		}
		// Walk visits only named nodes, but the parser records a demanded token
		// that was never typed as an anonymous zero-width MISSING token.
		for _, missing := range missingAnonymousTokens(node) {
			f := Fault{Kind: FaultMissingToken, Start: missing.StartByte(), End: missing.EndByte(), Name: missing.Kind()}
			if missing.Kind() == ";" && isBindingEntry(node.Kind()) {
				f = tokens.missingSemicolon(tokens.before(f.Start), f, "")
			}
			faults = append(faults, f)
		}
		return true
	})
	return faults
}

// Diagnostics returns syntax diagnostics derived from ERROR and MISSING nodes.
// It trusts the parser's guess about a missing ';'. RepairResult.Diagnostics
// reports the same errors with that guess checked.
func (t *Tree) Diagnostics() []Diagnostic {
	return t.diagnose(func(Fault) bool { return true })
}

// diagnose renders the tree's faults. confirmed decides whether a missing ';'
// may be named; an unconfirmed one keeps its place with the generic message.
func (t *Tree) diagnose(confirmed func(Fault) bool) []Diagnostic {
	faults := t.Faults()
	var precise []int
	covers := map[int]int{}
	for _, f := range faults {
		if f.Kind != FaultUnknown {
			precise = append(precise, f.Start)
			covers[f.Start] = max(covers[f.Start], f.covers)
		}
	}
	sort.Ints(precise)
	diagnostics := make([]Diagnostic, 0, len(faults))
	for _, f := range faults {
		if f.Kind == FaultUnknown {
			// A fault inside this one, or one whose misread text reaches this one,
			// says more about the same problem.
			i := sort.SearchInts(precise, f.Start)
			if i < len(precise) && precise[i] <= f.End || i > 0 && covers[precise[i-1]] > f.Start {
				continue
			}
		}
		code := "syntax-error"
		if f.Kind == FaultMissingNode {
			code = "missing-syntax"
		}
		if f.Kind == FaultMissingSemicolon && !confirmed(f) {
			f.Kind = FaultUnknown
		}
		diagnostics = append(diagnostics, Diagnostic{
			Message: f.message(),
			Range:   t.lines.RangeAt(f.Start, f.End),
			Code:    code,
		})
	}
	return diagnostics
}

func (f Fault) message() string {
	switch f.Kind {
	case FaultMissingNode:
		return "syntax error: expected " + f.Name
	case FaultMissingToken:
		return "syntax error: expected '" + f.Name + "'"
	case FaultMissingSemicolon:
		if f.Name != "" {
			return "syntax error: missing ';' before '" + f.Name + "'"
		}
		return "syntax error: missing ';' after binding"
	case FaultNoValue:
		return "syntax error: attribute '" + f.Name + "' has no value (expected '" + f.Name + " = <value>;')"
	case FaultUnclosed:
		return "syntax error: unclosed '" + f.Name + "' (expected '" + closers[f.Name] + "')"
	}
	return "syntax error"
}

var closers = map[string]string{"{": "}", "[": "]", "(": ")", `"`: `"`}

// ErrorCount returns the number of ERROR and MISSING nodes in the tree.
func (t *Tree) ErrorCount() int {
	count := 0
	t.Walk(func(node Node) bool {
		if node.IsMissing() || node.Kind() == "ERROR" {
			count++
		}
		if !node.HasError() {
			return false
		}
		count += len(missingAnonymousTokens(node))
		return true
	})
	return count
}

// isBindingEntry reports whether kind is a binding-set entry terminated by `;`,
// where a MISSING ";" reads better as the classified missing-semicolon hint.
func isBindingEntry(kind string) bool {
	switch kind {
	case "binding", "inherit", "inherit_from":
		return true
	default:
		return false
	}
}

// missingAnonymousTokens returns node's anonymous MISSING token children,
// scanning all children because unnamed punctuation is invisible to the
// named-only Walk.
func missingAnonymousTokens(node Node) []Node {
	var missing []Node
	for _, child := range rawChildren(node) {
		if child.IsMissing() && !child.isNamed() {
			missing = append(missing, child)
		}
	}
	return missing
}

// rawChildren returns all children of node, named and anonymous alike.
func rawChildren(node Node) []Node {
	return node.children(false)
}

// tokenIndex answers questions about the tokens around a fault. Tokens are read
// left to right, so they stay reliable where the parser had to guess.
type tokenIndex struct {
	src    []byte
	tokens []Token
	// inString[i] is set when the text after tokens[i] is string content.
	inString []bool
}

func newTokenIndex(src []byte) *tokenIndex {
	x := &tokenIndex{src: src}
	var open []TokenKind
	for _, tok := range Lex(src) {
		switch tok.Kind {
		case TokenComment:
			continue
		case TokenStringOpen, TokenInterpOpen:
			open = append(open, tok.Kind)
		case TokenStringClose, TokenInterpClose:
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
		x.tokens = append(x.tokens, tok)
		x.inString = append(x.inString, len(open) > 0 && open[len(open)-1] == TokenStringOpen)
	}
	return x
}

// before returns the index of the last token that starts before off, or -1.
func (x *tokenIndex) before(off int) int {
	return sort.Search(len(x.tokens), func(i int) bool { return x.tokens[i].Start >= off }) - 1
}

// text returns the text of token i, or "" when there is none.
func (x *tokenIndex) text(i int) string {
	if i < 0 || i >= len(x.tokens) {
		return ""
	}
	return string(x.src[x.tokens[i].Start:x.tokens[i].End])
}

// missingSemicolon returns the fault for a binding whose last token is i and
// which name follows, or otherwise when a ';' cannot go there.
func (x *tokenIndex) missingSemicolon(i int, otherwise Fault, name string) Fault {
	switch x.text(i) {
	case "", ";", "{", "=", ",":
		return otherwise
	}
	if x.inString[i] {
		return otherwise
	}
	end := x.tokens[i].End
	return Fault{Kind: FaultMissingSemicolon, Anchor: end, Start: end, End: end, Name: name}
}

// classify explains an ERROR node when its shape is a common half-typed one.
func (x *tokenIndex) classify(node Node) Fault {
	f := Fault{Start: node.StartByte(), End: node.EndByte()}
	if name, ok := x.loneName(node); ok {
		f.Kind, f.Name = FaultNoValue, name
		return f
	}
	raw := rawChildren(node)
	if len(raw) > 0 && raw[0].Kind() == "=" {
		// The parser read the next binding's name as part of this one's value.
		if last, name, ok := x.beforeName(raw[0].StartByte()); ok {
			f = x.missingSemicolon(last, f, name)
			f.covers = raw[0].StartByte()
			return f
		}
		return f
	}
	switch text := node.Text(); {
	case text == "in", text == "}" && node.Parent().Kind() == "binding":
		return x.missingSemicolon(x.before(f.Start), f, "")
	case len(raw) == 1 && closers[text] != "" && !raw[0].isNamed():
		f.Kind, f.Name = FaultUnclosed, text
	}
	return f
}

// beforeName steps left over the attribute path that ends at the '=' at off. It
// returns the token before the path and the path's first name, which is "" when
// that is quoted.
func (x *tokenIndex) beforeName(off int) (last int, name string, ok bool) {
	i := x.before(off)
	if i+1 >= len(x.tokens) || x.tokens[i+1].Start != off {
		return 0, "", false // off is inside a longer token
	}
	for ; i >= 0; i -= 2 {
		switch x.tokens[i].Kind {
		case TokenIdent:
			name = x.text(i)
		case TokenStringClose:
			for name = ""; i > 0 && x.tokens[i].Kind != TokenStringOpen; i-- {
				if x.tokens[i].Kind == TokenInterpClose {
					return 0, "", false
				}
			}
		default:
			return 0, "", false
		}
		if x.text(i-1) != "." {
			return i - 1, name, true
		}
	}
	return 0, "", false
}

// loneName returns the attribute name an ERROR node wraps when nothing follows
// it. The parser reads `{ name }` as a formals node with one formal, and a name
// after other bindings as a bare identifier. Reading the next token keeps
// `name.` and `name b = 2;` out.
func (x *tokenIndex) loneName(node Node) (string, bool) {
	if node.Parent().Kind() == "formals" {
		return "", false
	}
	children := node.NamedChildren()
	for _, child := range children {
		if child.Kind() != "formals" {
			continue
		}
		if name, ok := singleFormalName(child); ok {
			next := x.text(x.before(child.EndByte()) + 1)
			return name, next != ":" && next != "@"
		}
	}
	if len(children) != 1 {
		return "", false
	}
	next := x.text(x.before(children[0].EndByte()) + 1)
	if next != "" && next != "}" {
		return "", false
	}
	return fullIdentifierText(children[0])
}

// singleFormalName returns the name of a formals node holding exactly one plain
// formal: a single identifier with no default and no `...` ellipsis, which is
// indistinguishable from a lone attribute typed into an attribute set.
func singleFormalName(formals Node) (string, bool) {
	if !formals.ChildByFieldName("ellipses").IsZero() {
		return "", false
	}
	kids := formals.NamedChildren()
	if len(kids) != 1 || kids[0].Kind() != "formal" {
		return "", false
	}
	formal := kids[0]
	if !formal.ChildByFieldName("default").IsZero() {
		return "", false
	}
	return fullIdentifierText(formal.ChildByFieldName("name"))
}

// fullIdentifierText returns node's text only when node is a real (non-missing)
// identifier whose text is provably the complete token in the source: non-empty
// and not abutting further identifier characters on either side. Error recovery
// must never let a diagnostic name a truncated identifier (reporting `wg` for a
// buffer that says `wg0`), so any node that fails this proof disqualifies the
// name-bearing hint entirely.
func fullIdentifierText(node Node) (string, bool) {
	if node.IsZero() || node.IsMissing() || node.Kind() != "identifier" {
		return "", false
	}
	start, end := node.StartByte(), node.EndByte()
	if start >= end || end > len(node.content) {
		return "", false
	}
	if start > 0 && isIdentifierByte(node.content[start-1]) {
		return "", false
	}
	if end < len(node.content) && isIdentifierByte(node.content[end]) {
		return "", false
	}
	return string(node.content[start:end]), true
}

// isIdentifierByte reports whether b can appear in a Nix identifier
// ([a-zA-Z_][a-zA-Z0-9_'-]*).
func isIdentifierByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '\'' || b == '-':
		return true
	default:
		return false
	}
}

// Walk calls fn for every named node, comments included, in depth-first order.
// Returning false skips the current node's children.
func (t *Tree) Walk(fn func(Node) bool) {
	if t == nil || t.source == nil || fn == nil {
		return
	}
	for i := int32(0); int(i) < len(t.nodes); {
		if node := (Node{t.source, i}); node.isNamed() && fn(node) {
			i++
		} else {
			i = t.nodes[i].next
		}
	}
}

// WalkNear is Walk without the nodes that do not touch the bytes from lo to hi.
func (t *Tree) WalkNear(lo, hi int, fn func(Node) bool) {
	t.Walk(func(n Node) bool { return n.StartByte() <= hi && lo <= n.EndByte() && fn(n) })
}

// Kind returns the tree-sitter node type.
func (n Node) Kind() string {
	if n.source == nil {
		return ""
	}
	symbol := n.nodes[n.index].symbol
	if symbol == symbolError {
		return "ERROR"
	}
	return symbolNames()[symbol]
}

// Text returns the source text covered by this node.
func (n Node) Text() string {
	if n.source == nil {
		return ""
	}
	return string(n.content[n.StartByte():n.EndByte()])
}

// View is Text without the copy. The string keeps the whole source in memory, so
// it is for values that live no longer than the tree.
func (n Node) View() string {
	if n.source == nil {
		return ""
	}
	text := n.content[n.StartByte():n.EndByte()]
	return unsafe.String(unsafe.SliceData(text), len(text))
}

// Range returns this node's LSP range.
func (n Node) Range() Range {
	if n.source == nil {
		return Range{}
	}
	return n.lines.RangeAt(n.StartByte(), n.EndByte())
}

// StartByte returns the byte offset where this node starts.
func (n Node) StartByte() int {
	if n.source == nil {
		return 0
	}
	return int(n.nodes[n.index].start)
}

// EndByte returns the byte offset just past this node.
func (n Node) EndByte() int {
	if n.source == nil {
		return 0
	}
	return int(n.nodes[n.index].end)
}

// ChildByFieldName returns a named field child.
func (n Node) ChildByFieldName(name string) Node {
	id := fieldID(name)
	if n.source == nil || id == 0 {
		return Node{}
	}
	for i, end := n.index+1, n.nodes[n.index].next; i < end; i = n.nodes[i].next {
		if n.nodes[i].field == id {
			return Node{n.source, i}
		}
	}
	return Node{}
}

// NamedChildren returns this node's named children without comments, which the
// grammar allows between any two tokens. The first child, or the child at an
// index, is therefore always syntax.
func (n Node) NamedChildren() []Node {
	return slices.DeleteFunc(n.NamedChildrenWithComments(), func(child Node) bool {
		return child.Kind() == "comment"
	})
}

// NamedChildrenWithComments returns this node's named children including
// comments, for code that must tell whether a position is inside one.
func (n Node) NamedChildrenWithComments() []Node {
	return n.children(true)
}

// children returns this node's children in source order, or only the named ones.
func (n Node) children(named bool) []Node {
	if n.source == nil {
		return nil
	}
	var children []Node
	for i, end := n.index+1, n.nodes[n.index].next; i < end; i = n.nodes[i].next {
		if child := (Node{n.source, i}); !named || child.isNamed() {
			children = append(children, child)
		}
	}
	return children
}

// ChildrenTouching returns the named children whose span contains the byte offset
// or ends at it, in source order. It does not visit the other children.
func (n Node) ChildrenTouching(offset int) []Node {
	if n.source == nil || offset < n.StartByte() || offset > n.EndByte() {
		return nil
	}
	// Starts never decrease in depth-first order, so the last descendant starting
	// at or before offset is in the last child that does. Go back from there.
	descendants := n.nodes[n.index+1 : n.nodes[n.index].next]
	last := n.index + int32(sort.Search(len(descendants), func(i int) bool {
		return int(descendants[i].start) > offset
	}))
	var touching []Node
	for last > n.index {
		child := n.childHolding(last)
		if int(n.nodes[child].end) < offset {
			break
		}
		if node := (Node{n.source, child}); node.isNamed() {
			touching = append(touching, node)
		}
		last = child - 1
	}
	slices.Reverse(touching)
	return touching
}

// childHolding returns the child of n that is or contains the descendant i. It
// climbs from i and goes over the children at the same time and stops at the
// first to arrive, so a descent is fast in a deep tree and in a wide one.
func (n Node) childHolding(i int32) int32 {
	for up, child := i, n.index+1; ; up, child = n.nodes[up].parent, n.nodes[child].next {
		if n.nodes[up].parent == n.index {
			return up
		}
		if n.nodes[child].next > i {
			return child
		}
	}
}

// Parent returns the node's parent, or the zero Node at the root.
func (n Node) Parent() Node {
	if n.source == nil || n.nodes[n.index].parent < 0 {
		return Node{}
	}
	return Node{n.source, n.nodes[n.index].parent}
}

// IsZero reports whether this is the zero Node, which stands for no node.
func (n Node) IsZero() bool {
	return n.source == nil
}

// IsMissing reports whether this node is a tree-sitter missing node.
func (n Node) IsMissing() bool {
	return n.flag(flagMissing)
}

// HasError reports whether this node is or contains a syntax error.
func (n Node) HasError() bool {
	return n.flag(flagError)
}

func (n Node) isNamed() bool {
	return n.flag(flagNamed)
}

func (n Node) flag(flag uint8) bool {
	return n.source != nil && n.nodes[n.index].flags&flag != 0
}

// Typed wrappers used by early static analysis.
type SelectExpr struct{ Node }
type Apply struct{ Node }
type Binding struct{ Node }
type List struct{ Node }
type PathLiteral struct{ Node }

// AsSelectExpr returns a select-expression wrapper when node has that kind.
func AsSelectExpr(node Node) (SelectExpr, bool) {
	return SelectExpr{Node: node}, node.Kind() == "select_expression"
}

// AsApply returns an apply-expression wrapper when node has that kind.
func AsApply(node Node) (Apply, bool) {
	return Apply{Node: node}, node.Kind() == "apply_expression"
}

// AsBinding returns a binding wrapper when node has that kind.
func AsBinding(node Node) (Binding, bool) {
	return Binding{Node: node}, node.Kind() == "binding"
}

// AsList returns a list-expression wrapper when node has that kind.
func AsList(node Node) (List, bool) {
	return List{Node: node}, node.Kind() == "list_expression"
}

// AsPathLiteral returns a path-literal wrapper when node has that kind.
func AsPathLiteral(node Node) (PathLiteral, bool) {
	return PathLiteral{Node: node}, node.Kind() == "path_expression"
}

// Function returns the function expression of an apply expression.
func (a Apply) Function() Node {
	return a.ChildByFieldName("function")
}

// Argument returns the argument expression of an apply expression.
func (a Apply) Argument() Node {
	return a.ChildByFieldName("argument")
}

// AttrPath returns the attrpath node for a binding.
func (b Binding) AttrPath() Node {
	return b.ChildByFieldName("attrpath")
}

// Expression returns the value expression for a binding.
func (b Binding) Expression() Node {
	return b.ChildByFieldName("expression")
}

// Elements returns named list elements.
func (l List) Elements() []Node {
	return l.NamedChildren()
}

func cloneBytes(content []byte) []byte {
	if len(content) == 0 {
		return nil
	}
	copied := make([]byte, len(content))
	copy(copied, content)
	return copied
}
