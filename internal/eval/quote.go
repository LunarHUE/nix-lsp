package eval

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// nixArgument returns a Nix expression whose value is v. Names from the workspace
// reach Nix only through it. JSON escapes line breaks and control characters, and
// the Nix string escapes quotes, backslashes and "${", so the text is one line
// that a name cannot leave.
func nixArgument(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return "null" // only strings, numbers and lists of them are passed
	}
	return "(builtins.fromJSON " + syntax.QuoteString(string(text)) + ")"
}

// unquoteNix reads a string literal as the repl prints it.
func unquoteNix(s string) (string, bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	s = s[1 : len(s)-1]
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			return "", false
		case '\\':
			i++
			if i == len(s) {
				return "", false
			}
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(s[i])
			}
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String(), true
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]|\x1b\\][^\a\x1b]*(?:\a|\x1b\\\\)")

// plain removes terminal colours and links.
func plain(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	return ansi.ReplaceAllString(s, "")
}
