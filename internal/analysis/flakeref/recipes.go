package flakeref

import (
	"bytes"
	"regexp"
	"strings"
)

// recipes.go finds the shell commands in Makefiles and justfiles.

var makeAssignment = regexp.MustCompile(`^\s*(?:export\s+|override\s+)*([A-Za-z0-9_.-]+)\s*(?:\?|:|::|:::|\+)?=\s*`)

func readMake(t text, cwd place) (refs []Ref) {
	oneShell := bytes.Contains(t.b, []byte("\n.ONESHELL:"))
	var recipe text
	run := func() {
		if len(recipe.b) > 0 {
			refs = append(refs, runScript(recipe, scope{cwd: cwd})...)
			recipe = text{}
		}
	}
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		if t.b[i] != '\t' {
			run()
			if at := makeAssignment.FindSubmatchIndex(t.b[i:end]); at != nil {
				value := t.slice(i+at[1], end)
				if string(t.b[i+at[2]:i+at[3]]) == "SHELL" {
					if program := (word{text: value}).program(); !isShell(strings.TrimSpace(program)) {
						return nil
					}
				}
				refs = append(refs, whole(makeValue(value), cwd)...)
			}
			i = next
			continue
		}
		for i++; i < end && strings.IndexByte("@-+ \t", t.b[i]) >= 0; i++ {
		}
		for {
			recipe.add(t, i, end)
			recipe.insert("\n", t.pos(max(end-1, 0)))
			more := end > i && t.b[end-1] == '\\'
			if i = next; !more || i >= len(t.b) {
				break
			}
			if t.b[i] == '\t' {
				i++
			}
			end, next = t.line(i)
		}
		recipe = expandMake(recipe)
		if !oneShell {
			run()
		}
	}
	run()
	return refs
}

// makeValue returns the value of a variable. A `#` starts a comment there, unless it
// has a backslash.
func makeValue(t text) (value text) {
	for i := 0; i < len(t.b); i++ {
		if bytes.HasPrefix(t.b[i:], []byte(`\#`)) {
			i++
		} else if t.b[i] == '#' {
			break
		}
		value.add(t, i, i+1)
	}
	return value
}

// expandMake puts something that the shell reader knows for the variables of make.
func expandMake(t text) (out text) {
	if bytes.IndexByte(t.b, '$') < 0 {
		return t
	}
	for i := 0; i < len(t.b); i++ {
		if t.b[i] != '$' || i+1 == len(t.b) {
			out.add(t, i, i+1)
			continue
		}
		at := t.pos(i)
		i++
		switch t.b[i] {
		case '$':
			out.add(t, i, i+1)
			if bytes.HasPrefix(t.b[i+1:], []byte("$")) {
				continue
			}
			// The shell sees the text after `$$`, which make leaves alone.
			for i+1 < len(t.b) && strings.IndexByte("({", t.b[i+1]) >= 0 {
				i++
				out.add(t, i, i+1)
			}
		case '(', '{':
			from, depth := i+1, 0
			for ; i < len(t.b); i++ {
				if c := t.b[i]; c == '(' || c == '{' {
					depth++
				} else if c == ')' || c == '}' {
					if depth--; depth == 0 {
						break
					}
				}
			}
			if string(t.b[from:min(i, len(t.b))]) == "CURDIR" {
				out.insert("${.here}", at)
			} else {
				out.insert("${.}", at)
			}
		default:
			out.insert("${.}", at)
		}
	}
	return out
}

var (
	justAssignment = regexp.MustCompile(`^(?:export\s+)?[A-Za-z_][A-Za-z0-9_-]*\s*:=\s*`)
	justShell      = regexp.MustCompile(`(?m)^set\s+shell\s*:=\s*\[\s*["']([^"']*)["']`)
	justDirectory  = regexp.MustCompile(`(?m)^set\s+(working-directory|no-cd)\b`)
)

func readJust(t text, cwd place) (refs []Ref) {
	if shell := justShell.FindSubmatch(t.b); shell != nil && !isShell(string(shell[1])) {
		return nil
	}
	anywhere := place{ok: true, dir: "."}
	if justDirectory.Match(t.b) {
		cwd = anywhere
	}
	at := cwd
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		line := t.b[i:end]
		switch {
		case len(line) == 0 || line[0] == ' ' || line[0] == '\t' || line[0] == '#':
		case line[0] == '[':
			if bytes.Contains(line, []byte("no-cd")) || bytes.Contains(line, []byte("working-directory")) {
				at = anywhere
			}
		default:
			if value := justAssignment.FindIndex(line); value != nil {
				refs = append(refs, justValue(t.slice(i+value[1], end), cwd)...)
				break
			}
			from := next
			for next < len(t.b) {
				stop, after := t.line(next)
				if stop > next && t.b[next] != ' ' && t.b[next] != '\t' {
					break
				}
				next = after
			}
			if bytes.IndexByte(line, ':') >= 0 {
				refs = append(refs, readRecipe(t.slice(from, next), at)...)
			}
			at = cwd
		}
		i = next
	}
	return refs
}

func justValue(t text, cwd place) []Ref {
	from, to := 0, len(bytes.TrimRight(t.b, " \t"))
	if to < 2 || t.b[0] != t.b[to-1] {
		return nil
	}
	inside := t.slice(from+1, to-1)
	switch t.b[0] {
	case '`':
		return runScript(expandJust(inside), scope{cwd: cwd})
	case '"', '\'':
		return whole(inside, cwd)
	}
	return nil
}

// readRecipe reads the body of a recipe. Each line runs in a shell of its own, unless
// the first one names an interpreter.
func readRecipe(t text, cwd place) (refs []Ref) {
	t = expandJust(unindent(t))
	if shell, known := interpreter(t.b); known {
		if !shell {
			return nil
		}
		return runScript(t, scope{cwd: cwd})
	}
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		for end > i && t.b[end-1] == '\\' && next < len(t.b) {
			end, next = t.line(next)
		}
		for i < end && strings.IndexByte("@- \t", t.b[i]) >= 0 {
			i++
		}
		refs = append(refs, runScript(t.slice(i, end), scope{cwd: cwd})...)
		i = next
	}
	return refs
}

// unindent removes the indentation of the first line that has text from every line.
func unindent(t text) (out text) {
	var indent []byte
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		if indent == nil && len(bytes.TrimSpace(t.b[i:end])) > 0 {
			line := t.b[i:end]
			indent = append([]byte{}, line[:len(line)-len(bytes.TrimLeft(line, " \t"))]...)
		}
		if bytes.HasPrefix(t.b[i:end], indent) {
			i += len(indent)
		} else {
			for i < end && (t.b[i] == ' ' || t.b[i] == '\t') {
				i++
			}
		}
		out.add(t, i, end)
		if next > end {
			out.insert("\n", t.pos(next-1))
		}
		i = next
	}
	return out
}

func expandJust(t text) (out text) {
	if !bytes.Contains(t.b, []byte("{{")) {
		return t
	}
	for i := 0; i < len(t.b); i++ {
		if !bytes.HasPrefix(t.b[i:], []byte("{{")) {
			out.add(t, i, i+1)
			continue
		}
		end := bytes.Index(t.b[i:], []byte("}}"))
		if end < 0 {
			return text{}
		}
		switch strings.TrimSpace(string(t.b[i+2 : i+end])) {
		case "justfile_directory()", "justfile_dir()":
			out.insert("${.here}", t.pos(i))
		default:
			out.insert("${.}", t.pos(i))
		}
		i += end + 1
	}
	return out
}

// whole returns the uses in a value that has nothing but outputs in it.
func whole(t text, cwd place) (refs []Ref) {
	for i := 0; i < len(t.b); {
		if bytes.IndexByte([]byte(" \t\r\n"), t.b[i]) >= 0 {
			i++
			continue
		}
		end := i
		for end < len(t.b) && bytes.IndexByte([]byte(" \t\r\n"), t.b[end]) < 0 {
			end++
		}
		ref, ok := word{text: t.slice(i, end)}.installable(Any, cwd)
		if !ok {
			return nil
		}
		refs, i = append(refs, ref), end
	}
	return refs
}
