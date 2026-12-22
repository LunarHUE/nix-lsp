package syntax

import "github.com/wesleybaldwin/nix-lsp/internal/textpos"

// Position is a zero-based LSP position, counted in UTF-16 code units.
type Position = textpos.Position

// Range identifies a half-open LSP range.
type Range = textpos.Range

// PositionAt converts a byte offset in the tree's content into an LSP position.
func (t *Tree) PositionAt(offset int) Position {
	if t == nil || t.source == nil {
		return Position{}
	}
	return t.lines.PositionAt(offset)
}

// OffsetAt converts an LSP position into a byte offset in the tree's content,
// clamping a position past the end of its line to the end of that line.
func (t *Tree) OffsetAt(pos Position) int {
	if t == nil || t.source == nil {
		return 0
	}
	return t.lines.OffsetAt(pos)
}
