package syntax

import "strings"

// IsPlainAttr reports whether s can be written as an attribute name without
// quotes.
func IsPlainAttr(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentifierByte(s[i]) {
			return false
		}
	}
	switch s {
	case "if", "then", "else", "assert", "with", "let", "in", "rec", "inherit", "or":
		return false
	}
	return true
}

// QuoteAttr returns s as an attribute name, quoted when it has to be.
func QuoteAttr(s string) string {
	if IsPlainAttr(s) {
		return s
	}
	return QuoteString(s)
}

var stringEscapes = strings.NewReplacer(
	`\`, `\\`, `"`, `\"`, "${", `\${`, "\n", `\n`, "\r", `\r`, "\t", `\t`)

// QuoteString returns a string literal whose value is s.
func QuoteString(s string) string {
	return `"` + EscapeString(s) + `"`
}

// EscapeString returns s as the content of a double-quoted string.
func EscapeString(s string) string {
	return stringEscapes.Replace(s)
}
