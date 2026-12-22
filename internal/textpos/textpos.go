// Package textpos converts between UTF-8 byte offsets and LSP positions (line
// plus UTF-16 column). It is the only place in the module allowed to do that
// conversion: a second implementation is how the server ended up with three
// slightly different ones, each rescanning the file from byte 0 on every call.
// TestOnlyTextposConvertsUTF16 enforces the rule.
package textpos

import (
	"bytes"
	"sort"
	"unicode/utf8"
)

// Position is a zero-based LSP position. Character is counted in UTF-16 code
// units, as required by the LSP specification.
type Position struct {
	Line      int
	Character int
}

// Range identifies a half-open LSP range.
type Range struct {
	Start Position
	End   Position
}

// Index answers conversions for one immutable text. Building it is one pass over
// the text; every lookup after that is a binary search, whatever the length of
// the file or of the line. It is safe for concurrent use.
type Index struct {
	size int
	// lines[i] is the byte offset where line i starts and ends[i] the offset
	// where its text stops, before the line terminator.
	lines []int
	ends  []int
	// wide lists the runes whose UTF-8 length differs from their UTF-16 length.
	// It is empty for ASCII text.
	wide []wideRune
}

type wideRune struct {
	start, end int
	// excess is the total of (UTF-8 bytes - UTF-16 units) up to and including
	// this rune.
	excess int
}

// NewIndex indexes content. Lines end at "\n", "\r\n" or a lone "\r", the three
// terminators the LSP specification names. The index does not retain content.
func NewIndex(content []byte) *Index {
	count := bytes.Count(content, []byte("\n")) + 1
	x := &Index{size: len(content), lines: make([]int, 1, count), ends: make([]int, 0, count)}
	excess := 0
	for i := 0; i < len(content); {
		switch b := content[i]; {
		case b == '\n':
			x.ends = append(x.ends, i)
			i++
			x.lines = append(x.lines, i)
		case b == '\r':
			x.ends = append(x.ends, i)
			i++
			if i < len(content) && content[i] == '\n' {
				i++
			}
			x.lines = append(x.lines, i)
		case b < utf8.RuneSelf:
			i++
		default:
			r, size := utf8.DecodeRune(content[i:])
			units := 1
			if r > 0xFFFF {
				units = 2
			}
			// An invalid byte decodes with size 1 and counts as one unit.
			if size != units {
				excess += size - units
				x.wide = append(x.wide, wideRune{start: i, end: i + size, excess: excess})
			}
			i += size
		}
	}
	x.ends = append(x.ends, len(content))
	return x
}

// PositionAt converts a byte offset into a position. Offsets outside the text
// clamp to its ends, an offset inside a rune resolves to the end of that rune,
// and an offset inside a line terminator resolves to the end of the line.
func (x *Index) PositionAt(offset int) Position {
	if offset <= 0 {
		return Position{}
	}
	if offset > x.size {
		offset = x.size
	}
	line := sort.SearchInts(x.lines, offset+1) - 1
	if offset > x.ends[line] {
		offset = x.ends[line]
	}
	// n counts the wide runes starting before offset.
	n := sort.Search(len(x.wide), func(i int) bool { return x.wide[i].start >= offset })
	if n > 0 && offset < x.wide[n-1].end {
		offset = x.wide[n-1].end
	}
	start := x.lines[line]
	return Position{Line: line, Character: offset - start - (x.excess(n) - x.excess(x.wideBefore(start)))}
}

// OffsetAt converts a position into a byte offset. A character past the end of
// its line clamps to the end of that line, before its terminator, and a line past
// the end of the text clamps to the end of the text. A position between the two
// halves of a surrogate pair resolves to the end of the character.
func (x *Index) OffsetAt(pos Position) int {
	if pos.Line < 0 {
		return 0
	}
	if pos.Line >= len(x.lines) {
		return x.size
	}
	start, end := x.lines[pos.Line], x.ends[pos.Line]
	if pos.Character <= 0 {
		return start
	}
	first := x.wideBefore(start)
	base := x.excess(first)
	// Find the wide runes of this line that begin before the wanted column.
	n := first + sort.Search(len(x.wide)-first, func(i int) bool {
		column := x.wide[first+i].start - start - (x.excess(first+i) - base)
		return column >= pos.Character
	})
	// Compare before adding so a huge client-supplied column cannot overflow.
	if pos.Character > end-start {
		return end
	}
	offset := start + pos.Character + x.excess(n) - base
	if n > first && offset < x.wide[n-1].end {
		offset = x.wide[n-1].end
	}
	if offset > end {
		return end
	}
	return offset
}

// RangeAt converts a half-open byte span into a range.
func (x *Index) RangeAt(start, end int) Range {
	return Range{Start: x.PositionAt(start), End: x.PositionAt(end)}
}

// wideBefore counts the wide runes that start before offset.
func (x *Index) wideBefore(offset int) int {
	return sort.Search(len(x.wide), func(i int) bool { return x.wide[i].start >= offset })
}

// excess returns the accumulated excess of the first n wide runes.
func (x *Index) excess(n int) int {
	if n == 0 {
		return 0
	}
	return x.wide[n-1].excess
}
