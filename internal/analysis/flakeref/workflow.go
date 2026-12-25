package flakeref

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
)

// workflow.go finds the shell commands in GitHub workflows and actions. It knows the
// part of YAML that people write those in, and skips the rest.

// scalar is one value in a YAML file.
type scalar struct {
	path []string // of keys; an item of a list has its number
	text text
	flow bool // `{ ... }`, not taken apart
}

type level struct {
	indent int
	name   string
	item   bool
	items  int // the number of items below it
}

func readYAML(t text) (scalars []scalar) {
	var open []level
	for i := 0; i < len(t.b); {
		end, next := t.line(i)
		start := i
		for i < end && t.b[i] == ' ' {
			i++
		}
		if i == end || t.b[i] == '#' || t.b[i] == '\t' || bytes.HasPrefix(t.b[start:end], []byte("---")) {
			i = next
			continue
		}
		for i < end && t.b[i] == '-' && (i+1 == end || t.b[i+1] == ' ') {
			col := i - start
			for len(open) > 0 && (open[len(open)-1].indent > col || open[len(open)-1].indent == col && open[len(open)-1].item) {
				open = open[:len(open)-1]
			}
			n := 0
			if len(open) > 0 {
				n = open[len(open)-1].items
				open[len(open)-1].items++
			}
			open = append(open, level{indent: col, name: strconv.Itoa(n), item: true})
			for i++; i < end && t.b[i] == ' '; i++ {
			}
		}
		indent := i - start
		if name, value, ok := yamlKey(t.b[i:end]); ok {
			for len(open) > 0 && open[len(open)-1].indent >= indent {
				open = open[:len(open)-1]
			}
			open = append(open, level{indent: indent, name: name})
			i += value
		} else if len(open) > 0 && open[len(open)-1].item {
			indent = open[len(open)-1].indent
		}
		path := make([]string, len(open))
		for n, l := range open {
			path[n] = l.name
		}
		var found []scalar
		found, i = yamlValue(t, i, indent)
		for _, s := range found {
			s.path = path
			scalars = append(scalars, s)
		}
	}
	return scalars
}

// yamlKey reads `key:` at the start of line, and returns where its value starts.
func yamlKey(line []byte) (name string, value int, ok bool) {
	if len(line) == 0 || strings.IndexByte("{[|>&*!%@`#", line[0]) >= 0 {
		return "", 0, false
	}
	end := 0
	if line[0] == '"' || line[0] == '\'' {
		n := bytes.IndexByte(line[1:], line[0])
		if n < 0 {
			return "", 0, false
		}
		name, end = string(line[1:n+1]), n+2
	} else {
		for end < len(line) && !(line[end] == ':' && (end+1 == len(line) || line[end+1] == ' ')) {
			end++
		}
		name = strings.TrimSpace(string(line[:end]))
	}
	if end >= len(line) || line[end] != ':' || end+1 < len(line) && line[end+1] != ' ' {
		return "", 0, false
	}
	for end++; end < len(line) && line[end] == ' '; end++ {
	}
	return name, end, true
}

// yamlValue reads the value at i. indent is that of its key. It returns where the next
// line to look at starts.
func yamlValue(t text, i, indent int) (found []scalar, after int) {
	end, next := t.line(i)
	if i < end && t.b[i] == '&' {
		for i < end && t.b[i] != ' ' {
			i++
		}
		for i < end && t.b[i] == ' ' {
			i++
		}
	}
	if i >= end || t.b[i] == '#' {
		return nil, next
	}
	switch c := t.b[i]; c {
	case '|', '>':
		body, after := yamlBlock(t, next, indent, c == '>')
		return []scalar{{text: body}}, after
	case '"', '\'':
		body, after, ok := yamlQuoted(t, i)
		if !ok {
			return nil, next
		}
		_, next = t.line(after)
		return []scalar{{text: body}}, next
	case '{':
		return []scalar{{text: t.slice(i, end), flow: true}}, next
	case '[':
		for i++; i < end && t.b[i] != ']'; i++ {
			from := i
			for i < end && t.b[i] != ',' && t.b[i] != ']' {
				i++
			}
			for from < i && strings.IndexByte(" \"'", t.b[from]) >= 0 {
				from++
			}
			to := i
			for from < to && strings.IndexByte(" \"'", t.b[to-1]) >= 0 {
				to--
			}
			found = append(found, scalar{text: t.slice(from, to)})
			if i < end && t.b[i] == ']' {
				break
			}
		}
		return found, next
	case '*', '!':
		return nil, next
	}
	stop, comment := yamlPlain(t, i, end)
	var body text
	body.add(t, i, stop)
	// The value goes on in the lines that are further in.
	for next < len(t.b) && !comment {
		start := next
		end, next = t.line(start)
		for i = start; i < end && t.b[i] == ' '; i++ {
		}
		if i == end || i-start <= indent || t.b[i] == '#' {
			return []scalar{{text: body}}, start
		}
		stop, comment = yamlPlain(t, i, end)
		body.insert(" ", t.pos(start))
		body.add(t, i, stop)
	}
	return []scalar{{text: body}}, next
}

// yamlPlain returns where the text of a line ends, and whether a comment follows.
func yamlPlain(t text, i, end int) (stop int, comment bool) {
	for stop = i; stop < end; stop++ {
		if t.b[stop] == '#' && (stop == i || t.b[stop-1] == ' ' || t.b[stop-1] == '\t') {
			comment = true
			break
		}
	}
	return i + len(bytes.TrimRight(t.b[i:stop], " \t")), comment
}

// yamlBlock reads the lines after `|` or `>`.
func yamlBlock(t text, i, indent int, fold bool) (body text, after int) {
	inside := -1
	for i < len(t.b) {
		end, next := t.line(i)
		col := i
		for col < end && t.b[col] == ' ' {
			col++
		}
		if col == end { // a blank line
			if inside >= 0 {
				body.insert("\n", t.pos(max(i-1, 0)))
			}
			i = next
			continue
		}
		if inside < 0 {
			inside = col - i
		}
		if col-i <= indent || col-i < inside {
			break
		}
		if n := len(body.b); fold && n > 0 && col-i == inside && body.b[n-1] == '\n' && (n < 2 || body.b[n-2] != '\n') {
			body.b[n-1] = ' '
		}
		body.add(t, i+inside, end)
		body.insert("\n", t.pos(end-1))
		i = next
	}
	return body, i
}

func yamlQuoted(t text, i int) (body text, after int, ok bool) {
	quote := t.b[i]
	for i++; i < len(t.b); i++ {
		switch c := t.b[i]; {
		case c == quote && quote == '\'' && i+1 < len(t.b) && t.b[i+1] == quote:
			i++
			body.add(t, i, i+1)
		case c == quote:
			return body, i + 1, true
		case c == '\\' && quote == '"' && i+1 < len(t.b):
			switch i++; t.b[i] {
			case 'n':
				body.insert("\n", t.pos(i))
			case 't':
				body.insert("\t", t.pos(i))
			case '"', '\\', '/', ' ':
				body.add(t, i, i+1)
			default:
				body.insert("\x01", t.pos(i)) // no use has any of the others
			}
		case c == '\n' || c == '\r':
			body.insert(" ", t.pos(i))
		default:
			body.add(t, i, i+1)
		}
	}
	return text{}, i, false
}

// step is one step of a job.
type step struct {
	job        string
	run        text
	shell, dir *text
	uses       string
	with       map[string]string
	unclear    bool // it is written in a form that is not taken apart
}

func readWorkflow(t text, top place) (refs []Ref) {
	scalars := readYAML(t)
	key := func(s scalar) string { return s.path[len(s.path)-1] }
	defaults := map[string]map[string]*text{} // by job, "" for the whole file
	var steps []*step
	stepOf := map[string]*step{}
	for _, s := range scalars {
		if len(s.path) == 0 {
			continue
		}
		if n := len(s.path); n >= 3 && s.path[n-3] == "defaults" && s.path[n-2] == "run" {
			job := strings.Join(s.path[:n-3], "\x00")
			if defaults[job] == nil {
				defaults[job] = map[string]*text{}
			}
			defaults[job][key(s)] = &s.text
		}
		i := slices.Index(s.path, "steps")
		if i < 0 || i+2 >= len(s.path) {
			if i >= 0 && s.flow {
				if j := strings.Join(s.path[:min(i+2, len(s.path))], "\x00"); stepOf[j] == nil {
					stepOf[j] = &step{unclear: true, job: strings.Join(s.path[:i], "\x00"), with: map[string]string{}}
					steps = append(steps, stepOf[j])
				}
			}
			continue
		}
		at := strings.Join(s.path[:i+2], "\x00")
		st := stepOf[at]
		if st == nil {
			st = &step{job: strings.Join(s.path[:i], "\x00"), with: map[string]string{}}
			stepOf[at] = st
			steps = append(steps, st)
		}
		switch name := s.path[i+2]; {
		case name == "with" && s.flow:
			st.unclear = true
		case name == "with" && len(s.path) == i+4:
			st.with[s.path[i+3]] = strings.TrimSpace(string(s.text.b))
		case len(s.path) != i+3:
		case name == "run":
			st.run = s.text
		case name == "shell":
			st.shell = &s.text
		case name == "working-directory":
			st.dir = &s.text
		case name == "uses":
			st.uses = string(s.text.b)
		}
	}

	// A job that checks out another repository, or this one in another place, has other
	// files at the top.
	foreign := map[string]bool{}
	for _, st := range steps {
		repository, path := st.with["repository"], st.with["path"]
		mine := repository == "" || strings.ReplaceAll(repository, " ", "") == "${{github.repository}}"
		elsewhere := path != "" && path != "."
		if st.unclear || strings.HasPrefix(st.uses, "actions/checkout@") && mine == elsewhere {
			foreign[st.job] = true
		}
	}
	for _, st := range steps {
		if len(st.run.b) == 0 || foreign[st.job] {
			continue
		}
		pick := func(own *text, name string) *text {
			if own != nil {
				return own
			}
			if t := defaults[st.job][name]; t != nil {
				return t
			}
			return defaults[""][name]
		}
		cwd := top
		if dir := pick(st.dir, "working-directory"); dir != nil {
			at := strings.TrimSpace(string(dir.b))
			if rest, ok := strings.CutPrefix(strings.ReplaceAll(at, " ", ""), "${{github.workspace}}"); ok {
				at = "." + rest
			}
			if strings.ContainsAny(at, "$~\\") || strings.HasPrefix(at, "/") {
				continue
			}
			cwd = top.join(at)
		}
		if shell := pick(st.shell, "shell"); shell != nil {
			if !slices.ContainsFunc(strings.Fields(string(shell.b)), func(s string) bool { return isShell(word{text: text{b: []byte(s)}}.program()) }) {
				continue
			}
			refs = append(refs, runScript(*shell, scope{cwd: cwd})...)
		}
		refs = append(refs, runScript(st.run, scope{cwd: cwd})...)
	}
	for _, s := range scalars {
		if s.flow || len(s.path) == 0 || bytes.IndexByte(s.text.b, '#') < 0 {
			continue
		}
		i := slices.Index(s.path, "steps")
		if i >= 0 && len(s.path) == i+3 && slices.Contains([]string{"run", "shell", "working-directory", "uses", "if"}, s.path[i+2]) {
			continue
		}
		if i >= 0 && foreign[strings.Join(s.path[:i], "\x00")] || i < 0 && len(foreign) > 0 && s.path[0] != "on" {
			continue
		}
		switch name := key(s); {
		case name == "description" || name == "name":
			refs = append(refs, prose(s.text, top)...)
		default:
			refs = append(refs, whole(s.text, top)...)
		}
	}
	return refs
}

// prose finds outputs in a sentence, such as "first build .#hello".
func prose(t text, cwd place) (refs []Ref) {
	kind, command := Any, false // command is set after "nix"
	for i := 0; i < len(t.b); {
		for i < len(t.b) && strings.IndexByte(" \t\n", t.b[i]) >= 0 {
			i++
		}
		from := i
		for i < len(t.b) && strings.IndexByte(" \t\n", t.b[i]) < 0 {
			i++
		}
		to := i
		for from < to && strings.IndexByte("(\"'`[", t.b[from]) >= 0 {
			from++
		}
		for from < to && strings.IndexByte(")\"'`],;:!?.", t.b[to-1]) >= 0 {
			to--
		}
		s := string(t.b[from:to])
		switch {
		case strings.HasPrefix(s, ".#"):
			if ref, ok := (word{text: t.slice(from, to)}).installable(kind, cwd); ok {
				refs = append(refs, ref)
			}
		case command:
			kind = nixCommands[s]
		}
		command = s == "nix"
		if to < i { // the end of a clause
			kind = Any
		}
	}
	return refs
}
