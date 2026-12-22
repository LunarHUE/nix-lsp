package server

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxFollowsSuggestions bounds the did-you-mean replacements offered for a
// dangling follows target.
const maxFollowsSuggestions = 3

// maxFollowsDistance is the largest Levenshtein distance a declared input name
// may sit from a dangling target segment to be offered as a replacement.
const maxFollowsDistance = 2

// flakeCodeActions builds the edit-based quick fixes for the workspace root
// flake.nix: remove an unused input, add it to the outputs formals, and
// did-you-mean replacements for a dangling follows target. Each action is gated
// on the exact diagnostic it fixes, so it appears only where that diagnostic is.
// Any non-root file, missing model, or diagnostics error yields no actions.
func (h *Handler) flakeCodeActions(ctx context.Context, fileID, uri string, requested syntax.Range) []CodeAction {
	if !h.isRootFlakeURI(uri) {
		return nil
	}
	model, err := facts.FlakeModel(ctx, h.memo, fileID)
	if err != nil || model == nil {
		return nil
	}
	diagnostics, err := facts.FileDiagnostics(ctx, h.memo, fileID)
	if err != nil {
		return nil
	}
	tree, err := facts.ParseTree(ctx, h.memo, fileID)
	if err != nil || tree == nil {
		return nil
	}

	var actions []CodeAction
	actions = append(actions, unusedInputActions(ctx, model, diagnostics, tree, uri, requested)...)
	actions = append(actions, danglingFollowsActions(ctx, model, diagnostics, tree, uri, requested)...)
	return actions
}

// unusedInputActions offers, for each unused-input diagnostic overlapping the
// requested range, a "Remove input" edit plus (when the outputs formals accept
// it) an "Add to outputs" edit. Both anchor the same diagnostic.
func unusedInputActions(ctx context.Context, file *flake.File, diagnostics []syntax.Diagnostic, tree *syntax.Tree, uri string, requested syntax.Range) []CodeAction {
	content := tree.Content()
	var actions []CodeAction
	for _, in := range file.Inputs {
		if !rangesOverlap(in.NameRange, requested) {
			continue
		}
		diag, ok := matchDiagnostic(diagnostics, flake.CodeUnusedInput, in.NameRange)
		if !ok {
			continue
		}
		if edits, ok := edit.Delete(content, in.Targets...); ok {
			actions = appendEditAction(ctx, actions, fmt.Sprintf("Remove input '%s'", in.Name), diag, tree, uri, edits)
		}
		if file.Outputs == nil {
			continue
		}
		if edits, ok := edit.InsertFormal(file.Outputs.FormalSlot, in.Name); ok {
			actions = appendEditAction(ctx, actions, fmt.Sprintf("Add '%s' to outputs", in.Name), diag, tree, uri, edits)
		}
	}
	return actions
}

// appendEditAction appends a quick fix for diag that applies edits, unless
// applying them would add a syntax error.
func appendEditAction(ctx context.Context, actions []CodeAction, title string, diag syntax.Diagnostic, tree *syntax.Tree, uri string, edits []edit.Edit) []CodeAction {
	if !edit.Check(ctx, tree.Content(), edits) {
		return actions
	}
	textEdits := make([]TextEdit, 0, len(edits))
	for _, e := range edits {
		textEdits = append(textEdits, TextEdit{
			Range:   protocolRange{Start: toProtocolPosition(tree.PositionAt(e.Start)), End: toProtocolPosition(tree.PositionAt(e.End))},
			NewText: e.Text,
		})
	}
	return append(actions, CodeAction{
		Title:       title,
		Kind:        "quickfix",
		Diagnostics: toProtocolDiagnostics([]syntax.Diagnostic{diag}),
		Edit:        &WorkspaceEdit{Changes: map[string][]TextEdit{uri: textEdits}},
	})
}

// danglingFollowsActions offers up to three did-you-mean replacements for each
// dangling follows target overlapping the requested range. Each edit rewrites
// the whole target string literal, preserving any nested path after the first
// slash.
func danglingFollowsActions(ctx context.Context, file *flake.File, diagnostics []syntax.Diagnostic, tree *syntax.Tree, uri string, requested syntax.Range) []CodeAction {
	names := declaredInputNames(file)
	var actions []CodeAction
	consider := func(target string, r syntax.Range) {
		if !rangesOverlap(r, requested) {
			return
		}
		diag, ok := matchDiagnostic(diagnostics, flake.CodeDanglingFollows, r)
		if !ok {
			return
		}
		seg, rest := splitFollowsTarget(target)
		start, end := tree.OffsetAt(r.Start), tree.OffsetAt(r.End)
		for _, name := range suggestFollowsNames(seg, names) {
			edits := []edit.Edit{{Start: start, End: end, Text: syntax.QuoteString(name + rest)}}
			actions = appendEditAction(ctx, actions, fmt.Sprintf("Change follows target to '%s'", name), diag, tree, uri, edits)
		}
	}
	for _, in := range file.Inputs {
		if in.HasTopFollows {
			consider(in.TopFollows, in.TopFollowsRange)
		}
		for _, edge := range in.Follows {
			consider(edge.Target, edge.TargetRange)
		}
	}
	return actions
}

// matchDiagnostic returns the diagnostic with the given code anchored exactly on
// r, mirroring how gitAddCodeAction pairs an action with its diagnostic.
func matchDiagnostic(diagnostics []syntax.Diagnostic, code string, r syntax.Range) (syntax.Diagnostic, bool) {
	for _, d := range diagnostics {
		if d.Code == code && d.Range == r {
			return d, true
		}
	}
	return syntax.Diagnostic{}, false
}

// declaredInputNames returns the names of every declared input.
func declaredInputNames(file *flake.File) []string {
	names := make([]string, 0, len(file.Inputs))
	for _, in := range file.Inputs {
		names = append(names, in.Name)
	}
	return names
}

// splitFollowsTarget splits a follows target into its first slash-segment and
// the remainder starting at the first slash (empty when there is none).
func splitFollowsTarget(target string) (seg, rest string) {
	if i := strings.IndexByte(target, '/'); i >= 0 {
		return target[:i], target[i:]
	}
	return target, ""
}

// suggestFollowsNames returns up to maxFollowsSuggestions declared input names
// within maxFollowsDistance edits of target, best (smallest distance) first,
// ties broken by name.
func suggestFollowsNames(target string, names []string) []string {
	type candidate struct {
		name string
		dist int
	}
	var candidates []candidate
	for _, name := range names {
		if d := levenshtein(target, name); d <= maxFollowsDistance {
			candidates = append(candidates, candidate{name: name, dist: d})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].dist != candidates[j].dist {
			return candidates[i].dist < candidates[j].dist
		}
		return candidates[i].name < candidates[j].name
	})
	out := make([]string, 0, maxFollowsSuggestions)
	for _, c := range candidates {
		out = append(out, c.name)
		if len(out) == maxFollowsSuggestions {
			break
		}
	}
	return out
}

// levenshtein returns the edit distance between a and b using a rolling row.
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
