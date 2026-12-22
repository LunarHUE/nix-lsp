package syntax

import (
	"context"
	"slices"
	"sort"
)

// repair.go inserts missing semicolons and checks each one by parsing again.
//
// An insertion is kept only when the file then has fewer syntax errors, and it
// goes right after a token, so never into a comment or a string. The repaired
// source is the original plus ';' bytes, which keeps line numbers and makes
// positions easy to map.
//
// Repair explains errors but does not decide whether there are any. Every
// diagnostic still comes from the original tree. Repair only decides whether a
// diagnostic may say that a ';' is missing.

// maxRepairAttempts bounds the parses one repair may cost.
const maxRepairAttempts = 10

// RepairStatus says how far a repair got.
type RepairStatus int

const (
	// RepairUntouched means nothing was inserted, either because the tree has no
	// errors or because no ';' helps.
	RepairUntouched RepairStatus = iota
	// RepairClean means the repaired tree has no errors.
	RepairClean
	// RepairPartial means the repaired tree has fewer errors but still some.
	RepairPartial
)

// RepairResult is the outcome of Repair.
type RepairResult struct {
	// Tree is the repaired tree, or the original one when nothing was inserted.
	Tree   *Tree
	Status RepairStatus
	// Inserted holds the offsets in the original content that got a ';',
	// ascending.
	Inserted []int
	original *Tree
}

// Repair tries to complete tree with missing semicolons. A tree without errors
// comes back at once. An error means ctx was cancelled.
func Repair(ctx context.Context, tree *Tree) (*RepairResult, error) {
	r := &RepairResult{Tree: tree, original: tree}
	if !tree.Root().HasError() {
		return r, nil
	}
	tried := make(map[int]bool)
	candidates := r.candidates(tried)
	errors := tree.ErrorCount()
	for attempt := 0; attempt < maxRepairAttempts && len(candidates) > 0; attempt++ {
		// Most files need every ';' at once, so try that before one at a time.
		try := candidates
		if attempt > 0 {
			try = candidates[:1]
		}
		if len(try) == 1 {
			tried[try[0]] = true
		}
		inserted := append(append([]int(nil), r.Inserted...), try...)
		sort.Ints(inserted)
		next, err := ParseCtx(ctx, insertSemicolons(tree.content, inserted))
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count := next.ErrorCount()
		switch {
		case count == 0:
			r.Close()
			r.Tree, r.Inserted, r.Status = next, inserted, RepairClean
			return r, nil
		case len(try) == 1 && count < errors:
			r.Close()
			r.Tree, r.Inserted, r.Status = next, inserted, RepairPartial
			errors = count
			candidates = r.candidates(tried)
		default:
			next.tree.Close()
			if len(try) == 1 {
				candidates = candidates[1:]
			}
		}
	}
	return r, nil
}

// Close frees the repaired tree now instead of when the garbage collector gets to
// it, which does not see how much memory the parser holds. Neither the tree nor
// its nodes may be used afterwards. The original tree stays usable.
func (r *RepairResult) Close() {
	if r.Tree != r.original {
		r.Tree.tree.Close()
	}
}

// candidates returns the original offsets where the current tree lacks a ';',
// ascending, without those already tried.
func (r *RepairResult) candidates(tried map[int]bool) []int {
	var offsets []int
	for _, f := range r.Tree.Faults() {
		if f.Kind != FaultMissingSemicolon {
			continue
		}
		if off := r.originalOffset(f.Anchor); !tried[off] {
			offsets = append(offsets, off)
		}
	}
	sort.Ints(offsets)
	return slices.Compact(offsets)
}

func insertSemicolons(src []byte, offsets []int) []byte {
	out := make([]byte, 0, len(src)+len(offsets))
	prev := 0
	for _, off := range offsets {
		out = append(append(out, src[prev:off]...), ';')
		prev = off
	}
	return append(out, src[prev:]...)
}

// originalOffset maps an offset in the repaired content to the original.
func (r *RepairResult) originalOffset(off int) int {
	n := 0
	for n < len(r.Inserted) && r.Inserted[n]+n < off {
		n++
	}
	return off - n
}

// MapPosition maps a position in the original content to the repaired content.
// A position where a ';' was inserted stays before it.
func (r *RepairResult) MapPosition(pos Position) Position {
	off := r.original.OffsetAt(pos)
	return r.Tree.PositionAt(off + sort.SearchInts(r.Inserted, off))
}

// Diagnostics returns the original tree's diagnostics. One that says a ';' is
// missing was proven by inserting it. Any other guess about a ';' keeps its place
// with the generic message.
func (r *RepairResult) Diagnostics() []Diagnostic {
	return r.original.diagnose(func(f Fault) bool {
		_, ok := slices.BinarySearch(r.Inserted, f.Anchor)
		return ok
	})
}
