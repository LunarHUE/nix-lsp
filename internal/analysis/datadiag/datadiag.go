// Package datadiag produces conservative dataset-backed diagnostics: a NixOS
// module option path that names no documented option (unknown-option) and a
// pkgs.<attr> select that names no channel package (unknown-package). Unlike the
// static package these depend on the loaded option/package index identity, not on
// file content alone, so they are computed in the server layer and appended to the
// published set rather than memoized. Both are the first diagnostics that can put
// a squiggle on otherwise-valid Nix, so every rule below bends toward silence: a
// path that does not clearly reach a known namespace, a wildcard instance segment,
// anything dynamic, or an unknown name with no near-miss suggestion is left alone.
package datadiag

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Diagnostic codes are stable, machine-readable identifiers keyed on by the code
// actions that offer the did-you-mean fixes.
const (
	// CodeUnknownOption marks a module option path segment that names no child of
	// a known, concrete option group.
	CodeUnknownOption = "unknown-option"
	// CodeUnknownPackage marks a pkgs.<attr> select that names no channel package.
	CodeUnknownPackage = "unknown-package"
)

// Diagnostic is a dataset diagnostic enriched with the ordered did-you-mean
// suggestions for its flagged range, so the server can both publish the plain
// syntax.Diagnostic and build one quick fix per suggestion (matching by code and
// range, exactly as the flake follows fix does). An unknown-option and an
// unknown-package are only ever emitted with at least one suggestion; an
// option-type-mismatch carries none.
type Diagnostic struct {
	syntax.Diagnostic
	// Suggestions are the replacement texts for the flagged range, best first. For
	// an option they are single child-segment names; for a package they are full
	// dotted attribute paths.
	Suggestions []string
}

const (
	// maxSuggestions caps the did-you-mean replacements offered for one diagnostic.
	maxSuggestions = 3
	// maxDistance is the largest Levenshtein distance an enum value may sit from
	// the flagged text to be offered as a suggestion.
	maxDistance = 2
	// maxUnwrap bounds every structural ascent/descent so a pathological tree
	// cannot spin. It mirrors the same guard in the scopes and flake CST helpers.
	maxUnwrap = 64
)

// nearest returns the candidates one typing mistake away from target, in order.
func nearest(target string, candidates []string) []string {
	var out []string
	for _, name := range candidates {
		if oneMistake(target, name) {
			out = append(out, name)
		}
	}
	return out
}

// oneMistake reports whether adding, dropping or changing one character, or
// swapping two neighbours, turns a into b. Names two mistakes apart are mostly two
// different names.
func oneMistake(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if a == b || len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return a[i:] == b[i+1:]
	}
	return a[i+1:] == b[i+1:] ||
		i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
}

// publish passes findings through the publish gate.
func publish(tree *syntax.Tree, findings []diag.Finding) []Diagnostic {
	var out []Diagnostic
	for _, p := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings) {
		out = append(out, Diagnostic{Diagnostic: p.Diagnostic, Suggestions: p.Fixes})
	}
	return out
}

// levenshtein returns the edit distance between a and b using a rolling row. It
// is a local copy of the twin in internal/server/flakeactions.go (the follows
// did-you-mean fix); this package cannot import server without an import cycle.
func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		curr := make([]int, len(br)+1)
		curr[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			curr[j] = minInt(minInt(prev[j]+1, curr[j-1]+1), prev[j-1]+cost)
		}
		prev = curr
	}
	return prev[len(br)]
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// attrsetBindingSet returns the binding_set of value when value, after
// unwrapping, is an attribute set (plain or rec), else a zero node.
func attrsetBindingSet(value syntax.Node) syntax.Node {
	node := syntax.Unwrap(value)
	switch node.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		for _, child := range node.NamedChildren() {
			if child.Kind() == "binding_set" {
				return child
			}
		}
	}
	return syntax.Node{}
}

// segmentText returns the static name of a single attrpath segment.
func segmentText(seg syntax.Node) (string, bool) {
	return syntax.StaticName(seg)
}
