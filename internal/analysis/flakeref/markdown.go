package flakeref

import (
	"bytes"
	"slices"
	"strings"
)

// markdown.go finds the commands in the code of Markdown files. Text that is not
// marked as code is not read.

var shellLanguages = words("sh bash shell console zsh shell-session shellsession sh-session terminal")

func readMarkdown(t text, start place) (refs []Ref) {
	cwd := start
	var paragraph text
	flush := func() {
		refs = append(refs, readSpans(paragraph, cwd)...)
		paragraph = text{}
	}
	comment := false
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		line := t.b[i:end]
		trimmed := bytes.TrimLeft(line, " \t>")
		if comment || bytes.HasPrefix(trimmed, []byte("<!--")) {
			flush()
			comment = !bytes.Contains(line, []byte("-->"))
			i = next
			continue
		}
		if mark := fence(trimmed); mark != "" {
			flush()
			language := strings.ToLower(strings.TrimLeft(string(trimmed[len(mark):]), " `~{."))
			if n := strings.IndexAny(language, " ,}:{\t"); n >= 0 {
				language = language[:n]
			}
			from := next
			for next < len(t.b) {
				var stop int
				at := next
				stop, next = t.line(next)
				if closing := bytes.TrimLeft(t.b[at:stop], " \t>"); fence(closing) != "" && strings.HasPrefix(string(closing), mark) && len(bytes.Trim(closing, mark[:1]+" \t")) == 0 {
					next, end = at, stop
					break
				}
				end = len(t.b)
			}
			if language == "" || slices.Contains(shellLanguages, language) {
				var found []Ref
				found, cwd = readFence(unindent(t.slice(from, max(from, next))), cwd)
				refs = append(refs, found...)
			}
			if _, after := t.line(next); next < len(t.b) {
				next = after
			}
			i = next
			continue
		}
		switch {
		case len(trimmed) == 0:
			flush()
		case trimmed[0] == '#':
			flush()
			cwd = start // another section, with other commands
			paragraph.add(t, i, end)
			flush()
		default:
			paragraph.add(t, i, end)
			paragraph.insert(" ", t.pos(max(end-1, 0)))
		}
		i = next
	}
	flush()
	return refs
}

// fence returns the marks that a line of code starts with, or "".
func fence(line []byte) string {
	for _, c := range []string{"`", "~"} {
		n := len(line) - len(bytes.TrimLeft(line, c))
		if n >= 3 && (c == "~" || bytes.IndexByte(line[n:], '`') < 0) {
			return string(line[:n])
		}
	}
	return ""
}

// readFence reads a block of commands. If some lines have a prompt, the others are what
// the commands print.
func readFence(t text, cwd place) ([]Ref, place) {
	var typed text
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		line := bytes.TrimLeft(t.b[i:end], " \t")
		if bytes.HasPrefix(line, []byte("$ ")) {
			i = end - len(line) + 2
			for end > i && t.b[end-1] == '\\' && next < len(t.b) {
				end, next = t.line(next)
			}
			typed.add(t, i, next)
		}
		i = next
	}
	if len(typed.b) > 0 {
		t = typed
	}
	in := scope{cwd: cwd}
	refs, after, ok := follow(t, in)
	if ok {
		return refs, after
	}
	// Such a block can have something that is no command. The lines of commands are
	// still that.
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		for end > i && t.b[end-1] == '\\' && next < len(t.b) {
			end, next = t.line(next)
		}
		found, after, ok := follow(t.slice(i, end), in)
		if refs = append(refs, found...); ok {
			in.cwd = after
		}
		i = next
	}
	return refs, in.cwd
}

// readSpans reads the code between backquotes.
func readSpans(t text, cwd place) (refs []Ref) {
	for i := 0; i < len(t.b); {
		if t.b[i] == '\\' {
			i += 2
			continue
		}
		if t.b[i] != '`' {
			i++
			continue
		}
		from := i
		for i < len(t.b) && t.b[i] == '`' {
			i++
		}
		marks := i - from
		end := i
		for end < len(t.b) {
			if t.b[end] != '`' {
				end++
				continue
			}
			n := end
			for n < len(t.b) && t.b[n] == '`' {
				n++
			}
			if n-end == marks {
				break
			}
			end = n
		}
		if end >= len(t.b) {
			continue // these are only marks
		}
		if code := t.slice(i, end); bytes.IndexByte(code.b, '#') >= 0 {
			if found := whole(code, cwd); found != nil {
				refs = append(refs, found...)
			} else {
				refs = append(refs, runScript(code, scope{cwd: cwd})...)
			}
		}
		i = end + marks
	}
	return refs
}
