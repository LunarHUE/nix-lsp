package symbols

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"
)

// The ranks of a match, best first. NoMatch comes after them.
const (
	Exact = iota
	Prefix
	Inside
	NoMatch
)

// Query is the text of a search, which ignores case.
type Query struct {
	text []byte // in lower case
	// common has, for each rank, the common names that match at least that well,
	// and grams what the signature of every other such name has.
	common [NoMatch]uint64
	grams  [NoMatch][]uint32
}

// NewQuery prepares a search for text. Every name matches an empty text.
func NewQuery(text string) *Query {
	q := &Query{text: []byte(strings.ToLower(text))}
	for i, name := range commonNames {
		for rank := q.Rank([]byte(name)); rank < NoMatch; rank++ {
			q.common[rank] |= 1 << i
		}
	}
	if len(q.text) > 0 {
		q.grams[Exact] = appendGrams(nil, slices.Concat([]byte{nameStart}, q.text, []byte{nameEnd}))
		q.grams[Prefix] = appendGrams(nil, slices.Concat([]byte{nameStart}, q.text))
		q.grams[Inside] = appendGrams(nil, q.text)
	}
	return q
}

// Rank returns how well name matches.
func (q *Query) Rank(name []byte) int {
	if len(q.text) == 0 {
		return Exact // all the same, so that the order of the files decides
	}
	var space [64]byte
	name = appendLower(space[:0], name)
	switch at := bytes.Index(name, q.text); {
	case at < 0:
		return NoMatch
	case at > 0:
		return Inside
	case len(name) > len(q.text):
		return Prefix
	}
	return Exact
}

// appendLower appends name in lower case to dst.
func appendLower(dst, name []byte) []byte {
	for i, c := range name {
		if c >= utf8.RuneSelf {
			return append(dst[:len(dst)-i], bytes.ToLower(name)...)
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}

// MayBeIn reports whether a source can hold a name that matches. A name stands in
// the source as it is, or with escapes in the quotes of an inherit.
func (q *Query) MayBeIn(src []byte) bool {
	lower := bytes.ToLower(src)
	return bytes.Contains(lower, q.text) || bytes.IndexByte(src, '\\') >= 0 && bytes.Contains(bytes.ToLower(unescape(src)), q.text)
}

func unescape(src []byte) []byte {
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) {
			i++
			switch c = src[i]; c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			}
		}
		out = append(out, c)
	}
	return out
}
