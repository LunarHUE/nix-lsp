package format

import (
	"bytes"
	"unicode/utf8"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
)

// window is how many characters Edits looks ahead, in both texts together, for
// the place where they agree again.
const window = 64

// Edits returns edits that turn old into new. A formatter mostly changes blanks,
// so Edits pairs the other characters and changes what is between them. Where the
// texts differ for longer than window, one edit replaces the rest.
func Edits(old, new []byte) []edit.Edit {
	a, b := characters(old), characters(new)
	same := func(i, j int) bool {
		return bytes.Equal(old[a[i].start:a[i].end], new[b[j].start:b[j].end])
	}
	// agree reports whether count characters from i and j on are the same, or all
	// up to the end of both texts.
	agree := func(i, j, count int) bool {
		for ; count > 0; i, j, count = i+1, j+1, count-1 {
			if i == len(a) || j == len(b) {
				return i == len(a) && j == len(b)
			}
			if !same(i, j) {
				return false
			}
		}
		return true
	}
	// next finds where the texts agree again. The further away, the more
	// characters have to agree.
	next := func(i, j int) (int, int) {
		for distance := range window {
			for x := range distance + 1 {
				y := distance - x
				if i+x <= len(a) && j+y <= len(b) && agree(i+x, j+y, min(max(distance, 1), 8)) {
					return i + x, j + y
				}
			}
		}
		return len(a), len(b)
	}

	var edits []edit.Edit
	oldEnd, newEnd := 0, 0 // the end of the last pair
	for i, j := 0, 0; ; i, j = i+1, j+1 {
		i, j = next(i, j)
		oldStart, newStart := len(old), len(new)
		if i < len(a) {
			oldStart = a[i].start
		}
		if j < len(b) {
			newStart = b[j].start
		}
		edits = appendChange(edits, old[:oldStart], oldEnd, new[newEnd:newStart])
		if i == len(a) {
			return edits // next then returned the end of both
		}
		oldEnd, newEnd = a[i].end, b[j].end
	}
}

// appendChange adds the edit that replaces old from start on with text.
func appendChange(edits []edit.Edit, old []byte, start int, text []byte) []edit.Edit {
	end := len(old)
	if bytes.Equal(old[start:end], text) {
		return edits
	}
	// An edit must not begin or end within "\r\n".
	if !bytes.ContainsRune(old[start:end], '\r') && !bytes.ContainsRune(text, '\r') {
		for start < end && len(text) > 0 {
			_, n := utf8.DecodeRune(old[start:end])
			if !bytes.HasPrefix(text, old[start:start+n]) {
				break
			}
			start, text = start+n, text[n:]
		}
		for start < end && len(text) > 0 {
			_, n := utf8.DecodeLastRune(old[start:end])
			if !bytes.HasSuffix(text, old[end-n:end]) {
				break
			}
			end, text = end-n, text[:len(text)-n]
		}
	}
	return append(edits, edit.Edit{Start: start, End: end, Text: string(text)})
}

type span struct{ start, end int }

// characters returns the characters of text that are not blanks.
func characters(text []byte) []span {
	var spans []span
	for i := 0; i < len(text); {
		_, n := utf8.DecodeRune(text[i:])
		if c := text[i]; c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			spans = append(spans, span{i, i + n})
		}
		i += n
	}
	return spans
}
