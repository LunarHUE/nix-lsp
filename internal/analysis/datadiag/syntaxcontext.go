package datadiag

import (
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// syntaxErrorCode is the stable code the syntax package puts on parse-error
// diagnostics (internal/syntax tree.Diagnostics); the enrichment below keys on it.
const syntaxErrorCode = "syntax-error"

// maxHintChildren caps how many child option names an "accepts options like"
// enrichment lists; real option groups have dozens, and four is enough to orient.
const maxHintChildren = 4

// EnrichSyntaxDiagnostics appends option names to syntax errors. An error whose
// path leads to an option group gains " — <path> accepts options like a, b, c, d".
// It runs behind the same module gate as the other option checks. Only messages
// change, and only in a fresh slice, because the caller's slice may be memoized.
func EnrichSyntaxDiagnostics(tree *syntax.Tree, errors []scopes.SyntaxError, index *options.Index, diags []syntax.Diagnostic) []syntax.Diagnostic {
	if tree == nil || index == nil {
		return diags
	}
	root, ok := index.Root()
	if !ok {
		return diags
	}
	hints := make(map[syntax.Diagnostic]string)
	for _, e := range errors {
		if e.Code != syntaxErrorCode {
			continue
		}
		if hint, ok := optionChildrenHint(root, e.Path); ok {
			hints[e.Diagnostic] = hint
		}
	}
	if len(hints) == 0 {
		return diags
	}
	if _, gated := gatherModuleBindings(tree, index); !gated {
		return diags
	}
	out := slices.Clone(diags)
	for i, d := range out {
		if hint, ok := hints[d]; ok {
			out[i].Message += " — " + hint
		}
	}
	return out
}

// optionChildrenHint resolves a composed binding path through the option trie
// (exact child first, then the "<name>"/"*" wildcard, exactly as the
// unknown-option walk descends) and renders the guidance suffix when the reached
// node has concrete documented children. A path that leaves the trie, module
// machinery, or a node with no concrete children yields ok=false and no
// enrichment.
func optionChildrenHint(root options.Cursor, segs []string) (string, bool) {
	if len(segs) > 0 && segs[0] == "config" {
		segs = segs[1:]
	}
	if len(segs) == 0 || firstSegmentSkip[segs[0]] {
		return "", false
	}
	cur := root
	for _, seg := range segs {
		if child, ok := cur.Child(seg); ok {
			cur = child
			continue
		}
		if wc, ok := cur.Wildcard(); ok {
			cur = wc
			continue
		}
		return "", false
	}
	names := cur.ChildNames()
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	if len(names) > maxHintChildren {
		names = names[:maxHintChildren]
	}
	return strings.Join(segs, ".") + " accepts options like " + strings.Join(names, ", "), true
}
