package flakeref

import (
	"bytes"
	"path"
	"slices"
	"strings"
)

// shell.go follows a shell script far enough to know which commands it has, and in
// which directory each of them runs.

// scope is where a script runs.
type scope struct {
	cwd    place
	self   place // the script itself, for $0
	direnv bool
	depth  int // of scripts in scripts
}

// shell is what the parts of one script share. A script is read twice, because a
// function or a variable can say more further down.
type shell struct {
	scope
	refs []Ref
	bad  bool // the script has a syntax that is not understood

	// What the first reading found out.
	first     *shell
	assigned  map[string]int  // how often a variable gets a value
	moves     map[string]bool // functions that leave another working directory behind
	calls     []functionCall
	elsewhere map[string]bool // functions that run in more than one directory

	vars map[string]variable
}

// variable is one with a single value. Its place is that of value, unless the value is
// relative to the place where someone uses it.
type variable struct {
	value word
	place place
}

type functionCall struct {
	caller, callee string
	moved          bool // since callee was defined
}

const (
	maxScripts = 4
	maxNested  = 60
)

func runScript(t text, in scope) []Ref {
	refs, _, _ := follow(t, in)
	return refs
}

// follow returns the uses in a script, and the working directory at its end. ok is
// false for a script that is not understood.
func follow(t text, in scope) (refs []Ref, end place, ok bool) {
	if in.depth++; in.depth > maxScripts {
		return nil, place{}, false
	}
	first := newShell(in, nil)
	first.run(t)
	if first.bad {
		return nil, place{}, false
	}
	first.elsewhere = map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, c := range first.calls {
			if (c.moved || first.elsewhere[c.caller]) && !first.elsewhere[c.callee] {
				first.elsewhere[c.callee], changed = true, true
			}
		}
	}
	second := newShell(in, first)
	end = second.run(t)
	return second.refs, end, true
}

func newShell(in scope, first *shell) *shell {
	return &shell{scope: in, first: first, assigned: map[string]int{}, moves: map[string]bool{}, vars: map[string]variable{}}
}

func (s *shell) run(t text) (end place) {
	r := &reader{shell: s, t: t, cwd: s.cwd, defined: map[string]place{}}
	for r.i < len(t.b) && !s.bad {
		if end := r.list(); end != "" {
			s.bad = true // a `)` or `fi` that nothing opened
		}
	}
	if s.bad {
		s.refs = nil
	}
	return r.cwd
}

// reader goes through the commands of a script.
type reader struct {
	*shell
	t   text
	i   int
	cwd place

	bodies  int // where the text of the next here-document starts, if after i
	nested  int
	unsure  int // of blocks that may not run
	inside  string
	defined map[string]place // the functions, and where they were defined
	last    []command        // what the innermost $() runs
}

// command is a simple command that was run in cwd.
type command struct {
	words []word
	cwd   place
}

func (r *reader) peek(n int) byte {
	if r.i+n < len(r.t.b) {
		return r.t.b[r.i+n]
	}
	return 0
}

func (r *reader) has(s string) bool { return bytes.HasPrefix(r.t.b[min(r.i, len(r.t.b)):], []byte(s)) }

// blanks skips what separates words, and a comment.
func (r *reader) blanks() {
	for r.i < len(r.t.b) {
		switch {
		case r.peek(0) == ' ' || r.peek(0) == '\t':
			r.i++
		case r.has("\\\n"):
			r.i += 2
		case r.has("\\\r\n"):
			r.i += 3
		case r.has("\r\n"):
			r.i++
		case r.peek(0) == '#':
			n := bytes.IndexByte(r.t.b[r.i:], '\n')
			if n < 0 {
				n = len(r.t.b) - r.i
			}
			r.i += n
		default:
			return
		}
	}
}

func (r *reader) newline() {
	r.i++
	if r.bodies > r.i {
		r.i = r.bodies
	}
	r.bodies = 0
}

// gaps skips blanks and line breaks.
func (r *reader) gaps() {
	for r.blanks(); r.peek(0) == '\n'; r.blanks() {
		r.newline()
	}
}

// operator reads what ends a command.
func (r *reader) operator() string {
	r.blanks()
	if r.i >= len(r.t.b) {
		return ""
	}
	if r.peek(0) == '\n' {
		r.newline()
		return ";"
	}
	for _, op := range []string{"&&", "||", "|&", ";;&", ";;", ";&", ";", "|", "&"} {
		if r.has(op) {
			r.i += len(op)
			switch op {
			case "|&":
				return "|"
			case ";;&", ";&":
				return ";;"
			}
			return op
		}
	}
	return ""
}

// list reads commands up to one of ends, a `)` or the end of the text, and returns
// that. It reports any other word that ends a list the same way.
func (r *reader) list() (end string) {
	if r.nested++; r.nested > maxNested {
		r.bad = true
	}
	defer func() { r.nested-- }()
	for !r.bad {
		for r.gaps(); r.peek(0) == ';'; r.gaps() {
			if r.has(";;") || r.has(";&") {
				r.operator()
				return ";;"
			}
			r.i++
		}
		if r.i >= len(r.t.b) {
			return ""
		}
		if r.peek(0) == ')' {
			r.i++
			return ")"
		}
		if word := r.keyword(); slices.Contains([]string{"then", "elif", "else", "fi", "do", "done", "esac", "}"}, word) {
			r.i += len(word)
			return word
		}
		if r.chain() {
			return ";;"
		}
	}
	return ""
}

// keyword returns the plain word at i, without reading it.
func (r *reader) keyword() string {
	end := r.i
	for end < len(r.t.b) && !bytes.ContainsRune([]byte(" \t\r\n;&|()<>"), rune(r.t.b[end])) {
		end++
	}
	return string(r.t.b[r.i:end])
}

// chain reads commands joined by `&&`, `||` and `|`. It reports whether `;;` ended them.
func (r *reader) chain() (last bool) {
	before, onlyMoves, moves, lose := "", true, false, false
	for !r.bad {
		r.gaps()
		start, entry := r.i, r.cwd
		if before == "||" && moves {
			r.cwd = place{} // this runs if something before it failed, perhaps a cd
		}
		from := r.cwd
		moved := r.command()
		if r.i == start {
			r.bad = true
			return false
		}
		op := r.operator()
		if r.cwd != from {
			switch {
			case op == "|" || op == "&" || before == "|":
				r.cwd = from // it moved in a process of its own
			case before == "||" || before == "&&" && !onlyMoves:
				lose = true
			}
		}
		if before == "||" && r.cwd == from {
			r.cwd = entry
		}
		onlyMoves, moves = onlyMoves && moved, moves || moved
		switch op {
		case "&&", "||", "|":
			before = op
			continue
		}
		if lose {
			r.cwd = place{}
		}
		return op == ";;"
	}
	return false
}

// command reads one command. It reports whether it was a cd.
func (r *reader) command() bool {
	r.blanks()
	for word := r.keyword(); word == "!" || word == "time" || word == "coproc"; word = r.keyword() {
		r.i += len(word)
		r.blanks()
	}
	base := r.cwd
	switch word := r.keyword(); {
	case r.has("(("):
		r.arithmetic()
	case r.peek(0) == '(':
		r.i++
		r.expect(")")
		r.cwd = base
	case word == "{":
		r.i++
		r.expect("}")
	case word == "if":
		r.i += 2
		r.expect("then")
		base = r.cwd
		r.unsure++
		moved := false
		for !r.bad {
			end := r.list()
			moved = moved || r.cwd != base
			r.cwd = base
			if end == "elif" {
				r.expect("then")
			} else if end != "else" {
				r.bad = r.bad || end != "fi"
				break
			}
		}
		r.unsure--
		if moved {
			r.cwd = place{}
		}
	case word == "while" || word == "until":
		r.i += len(word)
		r.loop(func() { r.expect("do") })
	case word == "for" || word == "select":
		r.i += len(word)
		r.loop(r.forWords)
	case word == "case":
		r.i += 4
		r.cases()
	case word == "function":
		r.i += len(word)
		r.blanks()
		name := r.keyword()
		r.i += len(name)
		if r.blanks(); r.peek(0) == '(' {
			r.i++
			if r.blanks(); r.peek(0) == ')' {
				r.i++
			}
		}
		r.function(name)
		return false
	case word == "[[":
		r.i += 2
		r.test()
	default:
		return r.simple()
	}
	r.redirections()
	return false
}

func (r *reader) expect(end string) {
	if !r.bad && r.list() != end {
		r.bad = true
	}
}

func (r *reader) loop(head func()) {
	from, base := len(r.refs), r.cwd
	r.unsure++
	head()
	r.expect("done")
	r.unsure--
	if r.cwd != base {
		// The second round starts elsewhere.
		r.refs, r.cwd = r.refs[:from], place{}
	}
}

// forWords reads `x in a b; do`.
func (r *reader) forWords() {
	if r.blanks(); r.has("((") {
		r.arithmetic()
	} else {
		name := r.keyword()
		r.i += len(name)
		r.assigned[name] += 2
		if r.gaps(); r.keyword() == "in" {
			r.i += 2
			words, _ := r.words()
			for _, w := range words {
				r.addWhole(w)
			}
		}
	}
	r.operator()
	if r.gaps(); r.keyword() == "{" {
		r.bad = true // an old form without do
		return
	}
	if r.keyword() != "do" {
		r.bad = true
		return
	}
	r.i += 2
}

func (r *reader) cases() {
	r.blanks()
	r.word()
	if r.gaps(); r.keyword() != "in" {
		r.bad = true
		return
	}
	r.i += 2
	base, moved := r.cwd, false
	r.unsure++
	for !r.bad {
		if r.gaps(); r.keyword() == "esac" {
			r.i += 4
			break
		}
		if r.peek(0) == '(' {
			r.i++
		}
		for r.blanks(); r.peek(0) != ')'; r.blanks() {
			start := r.i
			if r.peek(0) == '|' {
				r.i++
			} else {
				r.word()
			}
			if r.i == start || r.bad {
				r.bad = true
				return
			}
		}
		r.i++
		end := r.list()
		moved = moved || r.cwd != base
		r.cwd = base
		if end == "esac" {
			break
		}
		r.bad = r.bad || end != ";;"
	}
	r.unsure--
	if moved {
		r.cwd = place{}
	}
}

// function reads the body of a function.
func (r *reader) function(name string) {
	r.gaps()
	base, from, outer := r.cwd, len(r.refs), r.inside
	r.inside = name
	r.command()
	r.inside = outer
	if r.cwd != base {
		r.moves[name] = true
	}
	r.cwd, r.defined[name] = base, base
	if r.first != nil && r.first.elsewhere[name] {
		kept := r.refs[:from]
		for _, ref := range r.refs[from:] {
			if (place{ok: true, sure: ref.Sure, dir: ref.Dir}) != base {
				kept = append(kept, ref)
			}
		}
		r.refs = kept
	}
}

// arithmetic skips `((...))`.
func (r *reader) arithmetic() {
	depth := 0
	for ; r.i < len(r.t.b); r.i++ {
		switch r.t.b[r.i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				r.i++
				return
			}
		}
	}
	r.bad = true
}

// test skips `[[ ... ]]`.
func (r *reader) test() {
	for !r.bad {
		if r.gaps(); r.i >= len(r.t.b) {
			r.bad = true
			return
		}
		if r.keyword() == "]]" {
			r.i += 2
			return
		}
		if strings.IndexByte("()<>&|;", r.peek(0)) >= 0 {
			r.i++
			continue
		}
		r.word()
	}
}

func (r *reader) redirections() {
	for !r.bad {
		if _, _, ok := r.redirection(); !ok {
			return
		}
	}
}

// redirection reads `> file` and the like. For a here-document it returns the text.
func (r *reader) redirection() (body text, document, ok bool) {
	r.blanks()
	start := r.i
	for c := r.peek(0); '0' <= c && c <= '9'; c = r.peek(0) {
		r.i++
	}
	if r.has("&>") {
		r.i++
	}
	switch {
	case r.has("<<<"):
		r.i += 3
	case r.has("<<"):
		r.i += 2
		body, ok = r.document()
		return body, ok, ok
	case r.has("<(") || r.has(">("), r.peek(0) != '<' && r.peek(0) != '>':
		r.i = start
		return text{}, false, false
	default:
		for r.i++; strings.IndexByte("<>&|", r.peek(0)) >= 0 && r.i < len(r.t.b); r.i++ {
		}
	}
	r.blanks()
	r.word()
	return text{}, false, true
}

// document returns the text of the here-document that r has just read `<<` of.
func (r *reader) document() (text, bool) {
	tabs := r.peek(0) == '-'
	if tabs {
		r.i++
	}
	r.blanks()
	end := r.word()
	if len(end.b) == 0 || !end.literal() {
		r.bad = true
		return text{}, false
	}
	at := r.bodies
	if at <= r.i {
		_, at = r.t.line(r.i)
	}
	var body text
	for at < len(r.t.b) {
		stop, next := r.t.line(at)
		if tabs {
			for at < stop && r.t.b[at] == '\t' {
				at++
			}
		}
		if string(r.t.b[at:stop]) == string(end.b) {
			r.bodies = next
			if !end.quoted {
				inner := *r
				inner.t, inner.i, inner.bodies, inner.last = body, 0, 0, nil
				for inner.i < len(body.b) && !r.bad {
					inner.quoted(&word{}, 0)
				}
			}
			return body, true
		}
		body.add(r.t, at, stop)
		body.insert("\n", r.t.pos(max(stop-1, 0)))
		at = next
	}
	r.bad = true
	return text{}, false
}

// words reads words and redirections up to the end of a simple command. body is the
// text of its here-document.
func (r *reader) words() (words []word, body *text) {
	for !r.bad {
		if document, is, ok := r.redirection(); ok {
			if is {
				body = &document
			}
			continue
		}
		if r.i >= len(r.t.b) || strings.IndexByte("\n;&|)", r.peek(0)) >= 0 {
			return words, body
		}
		if r.peek(0) == '(' {
			r.bad = true
			return words, body
		}
		words = append(words, r.word())
	}
	return words, body
}

// assignment returns the name in `name=` or `name+=` at i, and where the value starts.
func (r *reader) assignment() (name string, value int, more bool) {
	i := r.i
	for i < len(r.t.b) && (inName(rune(r.t.b[i])) && strings.IndexByte("-'+", r.t.b[i]) < 0) {
		i++
	}
	name = string(r.t.b[r.i:i])
	if name == "" || i >= len(r.t.b) || '0' <= name[0] && name[0] <= '9' {
		return "", 0, false
	}
	if r.t.b[i] == '[' {
		n := bytes.IndexAny(r.t.b[i:], "]\n")
		if n < 0 || r.t.b[i+n] != ']' {
			return "", 0, false
		}
		i, more = i+n+1, true
	}
	if bytes.HasPrefix(r.t.b[i:], []byte("+=")) {
		return name, i + 2, true
	}
	if i < len(r.t.b) && r.t.b[i] == '=' {
		return name, i + 1, more
	}
	return "", 0, false
}

// assign reads an assignment, if there is one at i.
func (r *reader) assign() bool {
	name, value, more := r.assignment()
	if name == "" {
		return false
	}
	r.i = value
	if r.assigned[name]++; more || r.unsure > 0 {
		r.assigned[name]++
	}
	if r.peek(0) == '(' {
		r.assigned[name]++
		r.i++
		var words []word
		for !r.bad {
			if r.gaps(); r.peek(0) == ')' {
				r.i++
				break
			}
			start := r.i
			if words = append(words, r.word()); r.i == start {
				r.bad = true
			}
		}
		if len(words) > 0 && isNix(words[0].program()) {
			r.nix(words[1:], nil) // the script runs it later
			return true
		}
		for _, w := range words {
			r.addWhole(w)
		}
		return true
	}
	w := r.word()
	r.addWhole(w)
	v := variable{value: w}
	if !w.literal() {
		v.place = w.path(r.cwd)
	}
	r.vars[name] = v
	return true
}

func (r *reader) simple() (moved bool) {
	assigned := false
	for !r.bad {
		r.redirections()
		if !r.assign() {
			break
		}
		assigned = true
	}
	if !assigned {
		start, name := r.i, r.keyword()
		r.i += len(name)
		if r.blanks(); name != "" && r.peek(0) == '(' {
			if r.i++; r.gapsAt(')') {
				r.function(name)
				return false
			}
		}
		r.i = start
	}
	var words []word
	if name := r.keyword(); slices.Contains([]string{"export", "local", "declare", "readonly", "typeset"}, name) {
		r.i += len(name)
		for !r.bad {
			r.redirections()
			if r.assign() {
				continue
			}
			if r.i >= len(r.t.b) || strings.IndexByte("\n;&|)", r.peek(0)) >= 0 {
				return false
			}
			start := r.i
			if r.word(); r.i == start {
				r.bad = true
			}
		}
		return false
	}
	words, body := r.words()
	if len(words) == 0 || r.bad {
		return false
	}
	r.last = append(r.last, command{words, r.cwd})
	return r.runCommand(words, body)
}

func (r *reader) gapsAt(c byte) bool {
	if r.blanks(); r.peek(0) == c {
		r.i++
		return true
	}
	return false
}

// word reads one word. It reads nothing at the end of a command.
func (r *reader) word() (w word) {
	for r.i < len(r.t.b) && !r.bad {
		switch c := r.t.b[r.i]; {
		case r.has("\\\n"):
			r.i += 2
		case r.has("\\\r\n"):
			r.i += 3
		case r.has("<(") || r.has(">("):
			r.i += 2
			r.substitution(')')
			w.hole(r.t.pos(r.i-1), place{})
		case strings.IndexByte(" \t\n;&|()<>", c) >= 0 || r.has("\r\n"):
			return w
		case c == '\\':
			if r.i++; r.i < len(r.t.b) {
				w.add(r.t, r.i, r.i+1)
				r.i++
			}
			w.quoted = true
		case c == '\'' || r.has("$'"):
			start := r.i + 1
			if c == '$' {
				start++
			}
			n := bytes.IndexByte(r.t.b[start:], '\'')
			if n < 0 {
				r.bad = true
				return w
			}
			w.add(r.t, start, start+n)
			w.quoted, r.i = true, start+n+1
		case c == '"' || r.has("$\""):
			if c == '$' {
				r.i++
			}
			r.i++
			w.quoted = true
			for r.i < len(r.t.b) && r.t.b[r.i] != '"' && !r.bad {
				r.quoted(&w, '"')
			}
			if r.i >= len(r.t.b) {
				r.bad = true
				return w
			}
			r.i++
		case c == '$' || c == '`':
			r.expansion(&w, false)
		case c == 0:
			r.bad = true
		default:
			w.add(r.t, r.i, r.i+1)
			r.i++
		}
	}
	return w
}

// quoted reads the next part of a text in double quotes.
func (r *reader) quoted(w *word, quote byte) {
	switch c := r.t.b[r.i]; {
	case r.has("\\\n"):
		r.i += 2
	case c == '\\' && r.i+1 < len(r.t.b):
		if next := r.t.b[r.i+1]; next != quote && strings.IndexByte("$`\\", next) < 0 {
			w.add(r.t, r.i, r.i+1)
		}
		w.add(r.t, r.i+1, r.i+2)
		r.i += 2
	case c == '$' || c == '`':
		r.expansion(w, true)
	case c == 0:
		r.bad = true
	default:
		w.add(r.t, r.i, r.i+1)
		r.i++
	}
}

func (w *word) hole(at int, p place) {
	w.b, w.at, w.holes = append(w.b, 0), append(w.at, int32(at)), append(w.holes, p)
}

// expansion reads what starts with `$` or a backquote.
func (r *reader) expansion(w *word, quoted bool) {
	start := r.t.pos(r.i)
	switch next := r.peek(1); {
	case r.t.b[r.i] == '`':
		r.i++
		w.hole(start, r.backquoted())
	case r.has("${{"):
		// GitHub puts a value here before the shell sees the script.
		n := bytes.Index(r.t.b[r.i:], []byte("}}"))
		if n < 0 {
			r.bad = true
			return
		}
		p := place{}
		if strings.TrimSpace(string(r.t.b[r.i+3:r.i+n])) == "github.workspace" {
			p = r.workspace()
		}
		w.hole(start, p)
		r.i += n + 2
	case r.has("$(("):
		r.i++
		r.arithmetic()
		w.hole(start, place{})
	case next == '(':
		r.i += 2
		w.hole(start, r.substitution(')'))
	case next == '{':
		r.i += 2
		from := r.i
		r.parameter(quoted)
		if r.bad {
			return
		}
		w.hole(start, r.valueOf(string(r.t.b[from:r.i-1])))
	case next == '_' || inName(rune(next)) && strings.IndexByte("-'+", next) < 0:
		from := r.i + 1
		if r.i = from + 1; next < '0' || next > '9' {
			for r.i < len(r.t.b) && inName(rune(r.t.b[r.i])) && strings.IndexByte("-'+", r.t.b[r.i]) < 0 {
				r.i++
			}
		}
		w.hole(start, r.valueOf(string(r.t.b[from:r.i])))
	case next != 0 && strings.IndexByte("@*#?!$-", next) >= 0:
		r.i += 2
		w.hole(start, place{})
	default:
		w.add(r.t, r.i, r.i+1)
		r.i++
	}
}

// parameter skips the rest of `${...}`, and reads the commands in it.
func (r *reader) parameter(quoted bool) {
	if r.nested++; r.nested > maxNested {
		r.bad = true
	}
	defer func() { r.nested-- }()
	var ignored word
	for r.i < len(r.t.b) && !r.bad {
		switch c := r.t.b[r.i]; {
		case c == '}':
			r.i++
			return
		case c == '\\':
			r.i = min(r.i+2, len(r.t.b))
		case c == '\'' && !quoted:
			n := bytes.IndexByte(r.t.b[r.i+1:], '\'')
			if n < 0 {
				r.bad = true
			}
			r.i += n + 2
		case c == '$' || c == '`':
			r.expansion(&ignored, quoted)
		default:
			r.i++
		}
	}
	r.bad = true
}

// substitution runs the commands of `$(...)`. It returns the path that they print, if
// that is known.
func (r *reader) substitution(end byte) place {
	inner := *r
	inner.last = nil
	got := inner.list()
	r.i, r.bodies = inner.i, inner.bodies
	if got != string(end) {
		r.bad = true
	}
	return inner.printed()
}

func (r *reader) backquoted() place {
	end := r.i
	for end < len(r.t.b) && r.t.b[end] != '`' {
		if r.t.b[end] == '\\' {
			end++
		}
		end++
	}
	if end >= len(r.t.b) {
		r.bad = true
		return place{}
	}
	inner := *r
	inner.t, inner.i, inner.bodies, inner.last = r.t.slice(r.i, end), 0, 0, nil
	if inner.list() != "" {
		r.bad = true
	}
	r.i = end + 1
	return inner.printed()
}

// printed returns the path that the commands of a substitution print.
func (r *reader) printed() place {
	if len(r.last) == 0 || len(r.last) > 3 {
		return place{}
	}
	for _, c := range r.last[:len(r.last)-1] {
		if s := c.words[0].String(); s != "cd" && s != "pushd" {
			return place{}
		}
	}
	c := r.last[len(r.last)-1]
	args := c.words[1:]
	for len(args) > 0 && args[0].String() == "--" {
		args = args[1:]
	}
	switch c.words[0].String() {
	case "pwd":
		return c.cwd
	case "dirname":
		if len(args) == 1 {
			if p := args[0].path(c.cwd); p.ok && p.dir != "." {
				p.dir = path.Dir(p.dir)
				return p
			}
		}
	case "realpath", "readlink":
		for len(args) > 1 && strings.HasPrefix(args[0].String(), "-") {
			args = args[1:]
		}
		if len(args) == 1 {
			return args[0].path(c.cwd)
		}
	case "git":
		at := c.cwd
		if len(args) > 2 && args[0].String() == "-C" {
			at, args = args[1].path(c.cwd), args[2:]
		}
		if len(args) == 2 && args[0].String() == "rev-parse" && args[1].String() == "--show-toplevel" {
			return at.top()
		}
	}
	return place{}
}

// workspace is where GitHub puts the repository.
func (r *reader) workspace() place { return r.scope.cwd.top() }

// valueOf returns the path that `${expression}` stands for.
func (r *reader) valueOf(expression string) place {
	name, directory := strings.CutSuffix(expression, "%/*")
	switch name {
	case "0", "BASH_SOURCE", "BASH_SOURCE[0]":
		if p := r.self; directory && p.ok {
			p.dir = path.Dir(p.dir)
			return p
		}
		if directory {
			return place{}
		}
		return r.self
	}
	if directory {
		return place{}
	}
	switch name {
	case ".here":
		return r.scope.cwd
	case "PWD":
		return r.cwd
	case "GITHUB_WORKSPACE":
		return r.workspace()
	}
	if strings.Contains(name, ":=") {
		name, _, _ = strings.Cut(name, ":=")
		r.assigned[name] += 2
		return place{}
	}
	if r.first == nil || r.first.assigned[name] != 1 {
		return place{}
	}
	v, ok := r.vars[name]
	if !ok {
		return place{}
	}
	if v.value.literal() {
		if s := v.value.String(); s != "." && !strings.HasPrefix(s, "./") && !strings.HasPrefix(s, "../") && s != ".." {
			return place{}
		}
		return v.value.path(r.cwd)
	}
	return v.place
}
