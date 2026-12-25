package server

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// LSP SymbolKind values used for document symbols.
const (
	symbolKindField    = 8
	symbolKindVariable = 13
	symbolKindObject   = 19
)

// LSP DocumentHighlightKind values.
const (
	highlightKindRead  = 2
	highlightKindWrite = 3
)

type textDocumentPositionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     protocolPosition       `json:"position"`
}

type referenceParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     protocolPosition       `json:"position"`
	Context      referenceContext       `json:"context"`
}

type referenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

type codeActionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Range        protocolRange          `json:"range"`
	Context      codeActionContext      `json:"context"`
}

type codeActionContext struct {
	Diagnostics []protocolDiagnostic `json:"diagnostics"`
	Only        []string             `json:"only"`
}

// Command is an LSP command a code action can run.
type Command struct {
	Title     string `json:"title"`
	Command   string `json:"command"`
	Arguments []any  `json:"arguments,omitempty"`
}

// TextEdit is a single LSP text edit: replace Range with NewText.
type TextEdit struct {
	Range   protocolRange `json:"range"`
	NewText string        `json:"newText"`
}

// WorkspaceEdit groups text edits per document URI.
type WorkspaceEdit struct {
	Changes map[string][]TextEdit `json:"changes,omitempty"`
	// DocumentChanges replaces Changes when the edit is for one version only.
	DocumentChanges []documentEdit `json:"documentChanges,omitempty"`
}

// CodeAction is a single LSP quick fix or rewrite. It carries either a
// client-executed Command (git-add) or a WorkspaceEdit (everything else), never both.
type CodeAction struct {
	Title       string               `json:"title"`
	Kind        string               `json:"kind,omitempty"`
	Diagnostics []protocolDiagnostic `json:"diagnostics,omitempty"`
	IsPreferred bool                 `json:"isPreferred,omitempty"`
	Command     *Command             `json:"command,omitempty"`
	Edit        *WorkspaceEdit       `json:"edit,omitempty"`
}

// SymbolInformation is the flat LSP workspace-symbol shape: a name, kind, and a
// single location.
type SymbolInformation struct {
	Name     string   `json:"name"`
	Kind     int      `json:"kind"`
	Location Location `json:"location"`
}

// FoldingRange is a single LSP folding range. The optional `kind` field is
// intentionally omitted: these ranges are structural regions, not comments or
// imports.
type FoldingRange struct {
	StartLine      int `json:"startLine"`
	StartCharacter int `json:"startCharacter"`
	EndLine        int `json:"endLine"`
	EndCharacter   int `json:"endCharacter"`
}

// DocumentSymbol is the hierarchical LSP document-symbol shape.
type DocumentSymbol struct {
	Name           string           `json:"name"`
	Kind           int              `json:"kind"`
	Range          protocolRange    `json:"range"`
	SelectionRange protocolRange    `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

// Location is an LSP location: a URI plus a range within it.
type Location struct {
	URI   string        `json:"uri"`
	Range protocolRange `json:"range"`
}

// DocumentHighlight is a single LSP document-highlight span.
type DocumentHighlight struct {
	Range protocolRange `json:"range"`
	Kind  int           `json:"kind"`
}

// documentSymbol answers textDocument/documentSymbol from the parse tree.
func (h *Handler) documentSymbol(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentParams]("documentSymbol", params)
	if err != nil {
		return nil, err
	}
	symbols := []DocumentSymbol{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return symbols, err
	}
	return append(symbols, documentSymbols(doc.tree)...), nil
}

// definition answers textDocument/definition.
func (h *Handler) definition(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams]("definition", params)
	if err != nil {
		return nil, err
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return nil, err
	}
	locations, err := h.definitionsIn(ctx, doc, syntax.Position(decoded.Position))
	switch {
	case err != nil || len(locations) == 0:
		return nil, err
	case len(locations) == 1:
		return &locations[0], nil
	}
	return locations, nil
}

// definitionsIn adds to definitionIn every place that sets an option, the flake's own
// outputs, nixpkgs, and what the callers of the file pass. What it finds in the workspace
// wins, unless that is only the name at pos itself, as for an option that a module sets
// or `inherit (pkgs) hello;`.
func (h *Handler) definitionsIn(ctx context.Context, doc *document, pos syntax.Position) ([]Location, error) {
	if input, err := h.definitionInFlake(ctx, doc, pos); err != nil {
		return nil, err
	} else if input != nil {
		return []Location{*input}, nil
	}
	if key, err := h.dataDefinition(ctx, doc, pos); err != nil {
		return nil, err
	} else if key != nil {
		return []Location{*key}, nil
	}
	if tests, err := h.goTestDefinitions(ctx, doc, pos); err != nil || len(tests) > 0 {
		return tests, err
	}
	if found, err := h.unitDefinition(ctx, doc, pos); err != nil || len(found) > 0 {
		return found, err
	}
	isHere := func(l Location) bool {
		r := syntax.Range{Start: syntax.Position(l.Range.Start), End: syntax.Position(l.Range.End)}
		return l.URI == doc.uri && rangesOverlap(r, syntax.Range{Start: pos, End: pos})
	}
	if places := h.evalDefinition(ctx, doc, pos); len(places) > 1 || len(places) == 1 && !isHere(places[0]) {
		return places, nil
	}
	local, err := h.definitionIn(ctx, doc, pos)
	if err != nil {
		return nil, err
	}
	if local != nil && !isHere(*local) {
		return []Location{*local}, nil
	}
	if file, err := h.scopesOf(ctx, doc); err != nil {
		return nil, err
	} else if target, ok := h.pathAt(doc, file, pos); ok && target.Exists == imports.Present && !isDir(target.Path) {
		return []Location{{URI: address(doc.snap, target.Path).URI}}, nil
	}
	if found, err := h.ownOutputDefinitions(ctx, doc, pos); err != nil || len(found) > 0 {
		return found, err
	}
	if found, err := h.nixpkgsDefinition(ctx, doc, pos); err != nil {
		return nil, err
	} else if found != nil {
		return []Location{*found}, nil
	}
	if found, err := h.passedDefinition(ctx, doc, pos); err != nil {
		return nil, err
	} else if found != nil {
		return []Location{*found}, nil
	}
	if local != nil {
		return []Location{*local}, nil
	}
	return nil, nil
}

// definitionInFlake jumps from a follows target or an outputs formal in a
// flake.nix to the input declaration. It runs before scope resolution because an
// outputs formal is itself a scope binding that would otherwise resolve to its own
// name.
func (h *Handler) definitionInFlake(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	if !doc.isFlake() {
		return nil, nil
	}
	model, err := doc.file.FlakeModel(ctx)
	if err != nil {
		return nil, err
	}
	return flakeDefinitionAt(model, doc.uri, pos), nil
}

// definitionIn is go to definition as far as the code of the workspace tells, without
// evaluation and nixpkgs.
func (h *Handler) definitionIn(ctx context.Context, doc *document, pos syntax.Position) (*Location, error) {
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	name, named := scopes.NameAt(doc.tree, pos)
	// `inherit (set) name;` binds the name too, so what set has goes first.
	if named && len(name.Path) > 0 {
		if at, ok := h.member(ctx, doc, file, name); ok {
			return at.location(doc), nil
		}
	}
	if location := definitionAt(file, doc.uri, pos); location != nil {
		return location, nil
	}
	if named && len(name.Path) == 0 {
		if at, ok := h.member(ctx, doc, file, name); ok {
			return at.location(doc), nil
		}
	}
	// A path literal jumps to the top of the file it leads to.
	// An editor cannot open a directory.
	if target, ok := h.importAt(doc, pos); ok && target.Exists == imports.Present && !isDir(target.Path) {
		return &Location{URI: address(doc.snap, target.Path).URI}, nil
	}
	return nil, ctx.Err()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// references answers textDocument/references using scope resolution.
func (h *Handler) references(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[referenceParams]("references", params)
	if err != nil {
		return nil, err
	}
	locations := []Location{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return locations, err
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	pos, declaration := syntax.Position(decoded.Position), decoded.Context.IncludeDeclaration
	locations = append(locations, referencesAt(file, doc.uri, pos, declaration)...)
	elsewhere, err := ownOutputReferences(ctx, doc, pos, declaration)
	if err != nil {
		return nil, err
	}
	uses, err := h.usesElsewhere(ctx, doc, pos, declaration)
	if err != nil {
		return nil, err
	}
	named, err := h.unitReferences(ctx, doc, pos, declaration)
	if err != nil {
		return nil, err
	}
	locations, uses = withoutUnits(locations, named), append(withoutUnits(uses, named), named...)
	seen := map[Location]bool{}
	return slices.DeleteFunc(append(append(locations, elsewhere...), uses...), func(l Location) bool {
		defer func() { seen[l] = true }()
		return seen[l]
	}), nil
}

// foldingRange answers textDocument/foldingRange from the parse tree.
func (h *Handler) foldingRange(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentParams]("foldingRange", params)
	if err != nil {
		return nil, err
	}
	ranges := []FoldingRange{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return ranges, err
	}
	return append(ranges, foldingRanges(doc.tree)...), nil
}

// codeAction answers textDocument/codeAction with the quick fixes for the
// diagnostics that overlap the requested range. Each fix is offered only where
// its diagnostic is, so the lightbulb never shows one that would not help. The
// rewrites for the start of the range come last. An editor that asks only for some
// kinds gets those.
func (h *Handler) codeAction(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[codeActionParams]("codeAction", params)
	if err != nil {
		return nil, err
	}
	actions := []CodeAction{}
	quickfix := quickfixRequested(decoded.Context.Only)
	rewrites, source := rewriteRequested(decoded.Context.Only), removeUnusedRequested(decoded.Context.Only)
	if !quickfix && !rewrites && !source {
		return actions, nil
	}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return actions, err
	}
	requested := syntax.Range{Start: syntax.Position(decoded.Range.Start), End: syntax.Position(decoded.Range.End)}
	if quickfix {
		actions, err = h.quickFixes(ctx, doc, decoded.Context.Diagnostics, requested)
	} else if source {
		actions, err = sourceActions(ctx, doc)
	}
	if err != nil {
		return nil, err
	}
	if rewrites && doc.isNix() {
		names, err := doc.file.Scopes(ctx)
		if err != nil {
			return nil, err
		}
		actions = append(actions, h.rewriteActions(doc, names, requested.Start)...)
	}
	if actions == nil {
		actions = []CodeAction{} // not null
	}
	return actions, ctx.Err()
}

// quickFixes returns the fixes for the diagnostics in the requested range. shown are
// the diagnostics that the editor sent.
func (h *Handler) quickFixes(ctx context.Context, doc *document, shown []protocolDiagnostic, requested syntax.Range) ([]CodeAction, error) {
	var actions []CodeAction
	untracked, err := h.gitAddActions(ctx, doc, requested)
	if err != nil {
		return nil, err
	}
	actions = append(actions, untracked...)
	if doc.state.OwnsLock(doc.path) {
		model, err := doc.file.FlakeModel(ctx)
		if err != nil {
			return nil, err
		}
		actions = append(actions, flakeCodeActions(ctx, doc, model, requested)...)
	}
	actions = append(actions, h.datasetCodeActions(ctx, doc, requested)...)
	if doc.isNix() {
		names, err := doc.file.Scopes(ctx)
		if err != nil {
			return nil, err
		}
		actions = append(actions, h.fixActions(ctx, doc, names, requested)...)
		actions = append(actions, h.mistakeActions(ctx, doc, requested)...)
		actions = append(actions, missingPackageActions(ctx, doc, shown, requested)...)
		actions = append(actions, h.dataKeyActions(ctx, doc, names, shown, requested)...)
		actions = append(actions, goTestActions(ctx, doc, names, shown, requested)...)
	}
	actions = append(actions, h.dedupeActions(ctx, doc, requested)...)
	actions = append(actions, h.updateHashActions(ctx, doc, requested)...)
	actions = withoutIgnored(doc.tree, actions)
	if doc.isNix() {
		actions = append(actions, ignoreActions(ctx, doc, shown, requested)...)
	}
	return actions, ctx.Err()
}

// gitAddCodeAction builds the quick fix for one untracked file. The command
// argument is the absolute path; the title shows it relative to the workspace.
func gitAddCodeAction(doc *document, target imports.Import, found []syntax.Diagnostic) CodeAction {
	display := target.Path
	if rel, ok := doc.state.Rel(target.Path); ok {
		display = rel
	}
	title := "Run git add " + display
	return CodeAction{
		Title:       title,
		Kind:        "quickfix",
		IsPreferred: true,
		Command:     &Command{Title: title, Command: commandGitAdd, Arguments: []any{target.Path}},
		Diagnostics: toProtocolDiagnostics(found),
	}
}

// quickfixRequested reports whether a code-action request accepts quick fixes.
// An absent or empty `only` accepts anything; otherwise an entry matches when it
// is empty, equals "quickfix", or is an ancestor kind of "quickfix" (LSP kind
// hierarchy: the action kind starts with the requested kind + ".").
func quickfixRequested(only []string) bool {
	if len(only) == 0 {
		return true
	}
	for _, kind := range only {
		if kind == "" || kind == "quickfix" || strings.HasPrefix("quickfix", kind+".") {
			return true
		}
	}
	return false
}

// rangesOverlap reports whether two ranges intersect, counting a shared
// endpoint as an overlap. A cursor (empty) range reduces to a position-in-range
// test.
func rangesOverlap(a, b syntax.Range) bool {
	return !positionLess(b.End, a.Start) && !positionLess(a.End, b.Start)
}

// documentHighlight answers textDocument/documentHighlight using scope
// resolution.
func (h *Handler) documentHighlight(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[textDocumentPositionParams]("documentHighlight", params)
	if err != nil {
		return nil, err
	}
	highlights := []DocumentHighlight{}
	doc, err := h.document(ctx, decoded.TextDocument.URI)
	if err != nil || doc == nil {
		return highlights, err
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	return append(highlights, documentHighlightsAt(file, syntax.Position(decoded.Position))...), nil
}

// definitionAt resolves the definition location for pos, or nil. A use jumps to
// the first definition of its variable; a position on a binding name resolves to
// that binding's own name (double-click friendly).
func definitionAt(file *scopes.File, uri string, pos syntax.Position) *Location {
	symbol, ok := file.SymbolAt(pos)
	if !ok {
		return nil
	}
	binding := symbol.Definition()
	if binding == nil {
		return nil
	}
	return &Location{URI: uri, Range: toProtocolRange(binding.NameRange)}
}

// unwrapParens strips parenthesized_expression wrappers.
func unwrapParens(node syntax.Node) syntax.Node {
	for node.Kind() == "parenthesized_expression" {
		next := node.ChildByFieldName("expression")
		if next.IsZero() {
			return node
		}
		node = next
	}
	return node
}

// rangeInside reports whether inner lies entirely within outer.
func rangeInside(inner, outer syntax.Range) bool {
	return !positionLess(inner.Start, outer.Start) && !positionLess(outer.End, inner.End)
}

// referencesAt returns the locations of every use of the variable under pos,
// optionally including its definitions. The cursor may sit on a definition or on
// any use. It returns nil when pos names nothing. Builtins have no declaration
// site, so includeDeclaration never adds one for them.
func referencesAt(file *scopes.File, uri string, pos syntax.Position, includeDeclaration bool) []Location {
	symbol, ok := file.SymbolAt(pos)
	if !ok {
		return nil
	}
	defs, refs := symbol.Occurrences()
	var locations []Location
	if includeDeclaration {
		for _, def := range defs {
			locations = append(locations, Location{URI: uri, Range: toProtocolRange(def.NameRange)})
		}
	}
	for _, ref := range refs {
		locations = append(locations, Location{URI: uri, Range: toProtocolRange(ref.Range)})
	}
	return locations
}

// foldingRanges walks the parse tree and emits a folding range for every
// multi-line foldable construct (attribute sets, let, lists, functions). Ranges
// that share both start and end line with an already-emitted range are dropped,
// which collapses parent/child chains like `x: { ... }` into a single fold. The
// result is sorted by start line.
func foldingRanges(tree *syntax.Tree) []FoldingRange {
	if tree == nil {
		return nil
	}

	var ranges []FoldingRange
	seen := make(map[[2]int]bool)
	tree.Walk(func(node syntax.Node) bool {
		if !isFoldableKind(node.Kind()) {
			return true
		}
		r := node.Range()
		if r.End.Line <= r.Start.Line {
			return true
		}
		key := [2]int{r.Start.Line, r.End.Line}
		if seen[key] {
			return true
		}
		seen[key] = true
		ranges = append(ranges, FoldingRange{
			StartLine:      r.Start.Line,
			StartCharacter: r.Start.Character,
			EndLine:        r.End.Line,
			EndCharacter:   r.End.Character,
		})
		return true
	})
	if ranges == nil {
		return nil
	}
	sort.SliceStable(ranges, func(i, j int) bool {
		return ranges[i].StartLine < ranges[j].StartLine
	})
	return ranges
}

// isFoldableKind reports whether a node kind produces a folding range.
func isFoldableKind(kind string) bool {
	switch kind {
	case "attrset_expression", "rec_attrset_expression", "let_expression",
		"list_expression", "function_expression":
		return true
	default:
		return false
	}
}

// rangeContainsPosition reports whether pos lies within the half-open range r.
func rangeContainsPosition(r syntax.Range, pos syntax.Position) bool {
	if positionLess(pos, r.Start) {
		return false
	}
	return positionLess(pos, r.End)
}

// positionLess reports whether a is strictly before b.
func positionLess(a, b syntax.Position) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Character < b.Character
}

// documentHighlightsAt returns a write highlight for every definition of the
// variable under pos and a read highlight for every use. The cursor may sit on
// either.
func documentHighlightsAt(file *scopes.File, pos syntax.Position) []DocumentHighlight {
	symbol, ok := file.SymbolAt(pos)
	if !ok {
		return nil
	}
	defs, refs := symbol.Occurrences()
	var highlights []DocumentHighlight
	for _, def := range defs {
		highlights = append(highlights, DocumentHighlight{
			Range: toProtocolRange(def.NameRange),
			Kind:  highlightKindWrite,
		})
	}
	for _, ref := range refs {
		highlights = append(highlights, DocumentHighlight{
			Range: toProtocolRange(ref.Range),
			Kind:  highlightKindRead,
		})
	}
	return highlights
}

// documentSymbols builds the hierarchical outline for a parsed file. It is total:
// malformed or unexpected nodes contribute no symbols rather than panicking.
func documentSymbols(tree *syntax.Tree) []DocumentSymbol {
	if tree == nil {
		return nil
	}
	var symbols []DocumentSymbol
	for _, child := range tree.Root().NamedChildren() {
		symbols = append(symbols, exprSymbols(child)...)
	}
	return symbols
}

// exprSymbols returns the document symbols an expression contributes at its own
// level, unwrapping let/with/function bodies to reach attribute sets.
func exprSymbols(expr syntax.Node) []DocumentSymbol {
	if expr.IsZero() {
		return nil
	}
	switch expr.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		return bindingSetSymbols(bindingSetChild(expr), false)
	case "let_expression":
		symbols := bindingSetSymbols(bindingSetChild(expr), true)
		return append(symbols, exprSymbols(expr.ChildByFieldName("body"))...)
	case "with_expression", "function_expression":
		return exprSymbols(expr.ChildByFieldName("body"))
	default:
		return nil
	}
}

// bindingSetSymbols turns each `name = value;` entry of a binding_set into a
// document symbol. letScope reports whether these are `let` bindings, which are
// classified as variables regardless of their value.
func bindingSetSymbols(set syntax.Node, letScope bool) []DocumentSymbol {
	if set.IsZero() {
		return nil
	}
	var symbols []DocumentSymbol
	for _, entry := range set.NamedChildren() {
		if entry.Kind() != "binding" {
			continue
		}
		if symbol, ok := bindingSymbol(entry, letScope); ok {
			symbols = append(symbols, symbol)
		}
	}
	return symbols
}

// bindingSymbol builds one document symbol for a `binding` node, nesting the
// symbols of an attribute-set value as children.
func bindingSymbol(entry syntax.Node, letScope bool) (DocumentSymbol, bool) {
	attrpath := entry.ChildByFieldName("attrpath")
	// Clients reject the whole outline if one symbol has a blank name.
	if attrpath.IsZero() || strings.TrimSpace(attrpath.Text()) == "" {
		return DocumentSymbol{}, false
	}

	children, isAttrset := valueChildren(entry.ChildByFieldName("expression"))
	kind := symbolKindField
	switch {
	case letScope:
		kind = symbolKindVariable
	case isAttrset:
		kind = symbolKindObject
	}

	return DocumentSymbol{
		Name:           attrpath.Text(),
		Kind:           kind,
		Range:          toProtocolRange(entry.Range()),
		SelectionRange: toProtocolRange(attrpath.Range()),
		Children:       children,
	}, true
}

// valueChildren returns the child symbols of a binding value and whether that
// value is an attribute set.
func valueChildren(value syntax.Node) ([]DocumentSymbol, bool) {
	if value.IsZero() {
		return nil, false
	}
	switch value.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		return bindingSetSymbols(bindingSetChild(value), false), true
	default:
		return nil, false
	}
}

// bindingSetChild returns the binding_set child of node, or a zero node.
func bindingSetChild(node syntax.Node) syntax.Node {
	for _, child := range node.NamedChildren() {
		if child.Kind() == "binding_set" {
			return child
		}
	}
	return syntax.Node{}
}

func toProtocolRange(r syntax.Range) protocolRange {
	return protocolRange{
		Start: toProtocolPosition(r.Start),
		End:   toProtocolPosition(r.End),
	}
}
