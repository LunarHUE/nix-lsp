// Package gotests finds the Go tests that the strings of a Nix file name, and the names
// that no test has.
package gotests

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxNames bounds the functions kept of one file.
const maxNames = 10000

// Func is a function with the name of a test.
type Func struct {
	Name string
	// Offset is where the name is in the file.
	Offset int
	// Method reports that it has a receiver, as the tests of a testify suite do.
	Method bool
}

// prefixes are how the names of what `go test` runs start.
var prefixes = []string{"Test", "Fuzz", "Benchmark", "Example"}

// IsName reports whether name can be the one of a test, fuzz test, benchmark or example.
// `Test` alone is left out, since it is a common word, and TestMain is no test.
func IsName(name string) bool {
	return name != "TestMain" && hasPrefix(name) && identifierEnd([]byte(name), 0) == len(name)
}

func hasPrefix(name string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool {
		rest, ok := strings.CutPrefix(name, prefix)
		first, _ := utf8.DecodeRuneInString(rest)
		return ok && rest != "" && !unicode.IsLower(first)
	})
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= utf8.RuneSelf
}

func identifierEnd(src []byte, at int) int {
	for at < len(src) && isWordByte(src[at]) {
		at++
	}
	return at
}

// special has the bytes that matter to scan in the middle of a line.
var special = [256]bool{'\n': true, '/': true, '`': true, '"': true, '\'': true}

// scan finds the functions of a Go file that start a line and have the name of a test. It
// reports false if there are more than maxNames. The names are parts of src.
func scan(src []byte) (funcs []Func, ok bool) {
	lineStart := true
	// skip goes on after the next end, or to the end of the file.
	skip := func(from int, end string) int {
		if i := bytes.Index(src[from:], []byte(end)); i >= 0 {
			return from + i + len(end)
		}
		return len(src)
	}
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '\n':
			lineStart = true
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			i = skip(i, "\n")
			lineStart = true
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i = skip(i+2, "*/")
		case c == '`':
			i, lineStart = skip(i+1, "`"), false
		case c == '"' || c == '\'':
			i, lineStart = quotedEnd(src, i), false
		case lineStart && (c == ' ' || c == '\t' || c == '\r'):
			i++
		case lineStart && bytes.HasPrefix(src[i:], []byte("func")):
			lineStart = false
			i += len("func")
			if f, found := function(src, i); found {
				if len(funcs) == maxNames {
					return funcs, false
				}
				funcs = append(funcs, f)
				i = f.Offset + len(f.Name)
			}
		default:
			lineStart = false
			for i++; i < len(src) && !special[src[i]]; i++ {
			}
		}
	}
	return funcs, true
}

// quotedEnd returns where the string or character that starts at i ends. A line break
// ends a broken one.
func quotedEnd(src []byte, i int) int {
	quote := src[i]
	for i++; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case quote:
			return i + 1
		case '\n':
			return i
		}
	}
	return len(src)
}

// function reads what follows the keyword func at i.
func function(src []byte, i int) (f Func, ok bool) {
	at := blankEnd(src, i)
	if at < len(src) && src[at] == '(' {
		line := src[at:]
		if end := bytes.IndexByte(line, '\n'); end >= 0 {
			line = line[:end]
		}
		end := bytes.IndexByte(line, ')')
		if end < 0 {
			return f, false
		}
		f.Method = true
		at = blankEnd(src, at+end+1)
	} else if at == i {
		return f, false
	}
	end := identifierEnd(src, at)
	next := blankEnd(src, end)
	if next == len(src) || src[next] != '(' && src[next] != '[' {
		return f, false
	}
	f.Name, f.Offset = string(src[at:end]), at
	return f, IsName(f.Name)
}

func blankEnd(src []byte, at int) int {
	for at < len(src) && (src[at] == ' ' || src[at] == '\t') {
		at++
	}
	return at
}

// maxDoc is how many lines of a comment describe shows.
const maxDoc = 30

// describe returns the comment above the function whose name is at offset, and its first
// line.
func describe(src []byte, offset int) string {
	start := bytes.LastIndexByte(src[:offset], '\n') + 1
	line, _, _ := bytes.Cut(src[start:], []byte("\n"))
	signature := strings.TrimSpace(string(line))
	if i := strings.Index(signature, ") {"); i >= 0 {
		signature = signature[:i+1]
	}
	var above []string // the comment, last line first
	block := false
	for start > 0 && len(above) < 1000 {
		from := bytes.LastIndexByte(src[:start-1], '\n') + 1
		text := strings.TrimRight(string(src[from:start-1]), " \t\r")
		switch trimmed := strings.TrimSpace(text); {
		case block:
			above = append(above, text)
			block = !strings.HasPrefix(trimmed, "/*")
			if !block {
				start = 0
				continue
			}
		case len(above) == 0 && strings.HasSuffix(trimmed, "*/"):
			above = append(above, text)
			if block = !strings.HasPrefix(trimmed, "/*"); !block {
				start = 0
				continue
			}
		case strings.HasPrefix(trimmed, "//go:"):
		case strings.HasPrefix(trimmed, "//"):
			above = append(above, trimmed)
		default:
			start = 0
			continue
		}
		start = from
	}
	if block {
		above = nil // it does not start
	}
	slices.Reverse(above)
	if len(above) > maxDoc {
		above = append(above[:maxDoc], "// ...")
	}
	return strings.Join(append(above, signature), "\n")
}
