// Package diag is the only way a semantic check may reach the user. Checks
// return Findings, and Publish decides which of them become diagnostics. Syntax
// errors do not go through it.
package diag

import (
	"cmp"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Finding is a problem a check is sure about. It cannot be shown until Publish
// has seen it.
type Finding struct {
	published Published
}

// Published is a finding that passed every gate.
type Published struct {
	syntax.Diagnostic
	// Fixes are replacement texts for the flagged range, best first.
	Fixes []string
}

// New records a finding at r. When r covers an attribute path, a package
// selection or a path literal, Publish also checks whether the code around it
// tests that the same thing exists.
func New(r syntax.Range, severity syntax.Severity, code, message string, fixes ...string) Finding {
	return Finding{Published{
		Diagnostic: syntax.Diagnostic{Range: r, Severity: severity, Code: code, Message: message},
		Fixes:      fixes,
	}}
}

// Publish returns the findings worth showing, in source order. It returns none
// for a tree with syntax errors, drops guarded findings, and keeps the first
// finding per code and range. It calls guards only when there is a finding, since
// most files have none and building the guards costs about as much as parsing.
func Publish(tree *syntax.Tree, guards func() *Guards, findings []Finding) []Published {
	if len(findings) == 0 || tree == nil || tree.Root().HasError() {
		return nil
	}
	guarded := guards()
	type key struct {
		code string
		at   syntax.Range
	}
	seen := make(map[key]bool)
	var out []Published
	for _, f := range findings {
		p := f.published
		k := key{p.Code, p.Range}
		if seen[k] || guarded.covers(tree, p.Range) {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b Published) int {
		return cmp.Or(
			cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
			cmp.Compare(a.Range.Start.Character, b.Range.Start.Character),
		)
	})
	return out
}
