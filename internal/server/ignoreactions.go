package server

import (
	"context"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scriptpath"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxIgnoreActions bounds the ignore fixes of one request. A larger selection
// would fill the menu with them.
const maxIgnoreActions = 10

// ignoreActions offers a comment that silences each diagnostic the editor shows in
// the requested range.
func ignoreActions(ctx context.Context, doc *document, shown []protocolDiagnostic, requested syntax.Range) []CodeAction {
	type place struct {
		code string
		line int
	}
	seen := map[place]bool{}
	var actions []CodeAction
	for _, s := range shown {
		d := s.diagnostic()
		shownAt := d.Range
		if d.Code == scriptpath.CodeMissingCommand {
			// There is no place for a comment in the script, so it goes above the string.
			if script := shellcode.At(doc.tree, d.Range.Start); script != nil && len(script.Lines()) > 0 {
				d.Range.Start = syntax.Position{Line: script.Lines()[0]}
			}
		}
		at := place{d.Code, d.Range.Start.Line}
		if seen[at] || !slices.Contains(codes.All(), d.Code) || !rangesOverlap(shownAt, requested) {
			continue
		}
		if seen[at] = true; len(seen) > maxIgnoreActions {
			break
		}
		edits, ok := ignore.Insert(doc.tree, d)
		if !ok {
			continue
		}
		before := len(actions)
		actions = appendEditAction(ctx, actions, "Ignore "+d.Code+" here", d, doc.tree, doc.uri, edits)
		if len(actions) > before {
			actions[before].Diagnostics = []protocolDiagnostic{s}
		}
	}
	return actions
}

// withoutIgnored drops the fixes of diagnostics that a comment silences.
func withoutIgnored(tree *syntax.Tree, actions []CodeAction) []CodeAction {
	if len(actions) == 0 {
		return actions
	}
	rules := ignore.Parse(tree)
	return slices.DeleteFunc(actions, func(a CodeAction) bool {
		return len(a.Diagnostics) > 0 && !slices.ContainsFunc(a.Diagnostics, func(d protocolDiagnostic) bool {
			return !rules.Silences(d.diagnostic())
		})
	})
}

// diagnostic returns the part of d that says what and where it is.
func (d protocolDiagnostic) diagnostic() syntax.Diagnostic {
	return syntax.Diagnostic{
		Code:    d.Code,
		Message: d.Message,
		Range:   syntax.Range{Start: syntax.Position(d.Range.Start), End: syntax.Position(d.Range.End)},
	}
}
