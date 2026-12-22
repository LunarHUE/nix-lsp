package edit

import (
	"bytes"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// InsertBinding adds binding, which includes its ';', right after an existing
// one. It gets its own line, indented alike, when the existing one has its line
// to itself. A comment that ends that line stays with the existing binding.
func InsertBinding(src []byte, after syntax.Target, binding string) ([]Edit, bool) {
	if after.End() == 0 || after.End() > len(src) {
		return nil, false
	}
	lineStart := bytes.LastIndexByte(src[:after.Start()], '\n') + 1
	indent := src[lineStart:after.Start()]
	lineEnd := len(src)
	if i := bytes.IndexByte(src[after.End():], '\n'); i >= 0 {
		lineEnd = after.End() + i
	}
	newline := "\n"
	if lineEnd > after.End() && src[lineEnd-1] == '\r' {
		lineEnd--
		newline = "\r\n"
	}
	rest := bytes.TrimLeft(src[after.End():lineEnd], " \t")
	if len(bytes.Trim(indent, " \t")) == 0 && (len(rest) == 0 || rest[0] == '#') {
		return []Edit{{Start: lineEnd, End: lineEnd, Text: newline + string(indent) + binding}}, true
	}
	return []Edit{{Start: after.End(), End: after.End(), Text: " " + binding}}, true
}
