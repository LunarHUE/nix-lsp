package shellcode

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// commands.go reads which programs a script starts by name. It knows the grammar of bash
// well enough to tell a command from an argument, and gives up on a script that has
// anything it does not know.

// Command is the name of a program where a script starts it: Text[Start:End].
type Command struct {
	Name       string
	Start, End int
}

// Commands is what a script starts. Builtins of the shell are not in it, and neither are
// names that are computed or have a slash.
type Commands struct {
	List []Command // in source order
	// Defined has the functions of the script.
	Defined map[string]bool
	// Optional has the names that the script tests for, as in `command -v jq`, or that
	// may fail, as in `jq . || true`.
	Optional map[string]bool
	// Complete says that nothing else can define a command or change PATH. It is false
	// for `source`, for a ${...} that can hold any code, and for a script that nixls
	// cannot read, which has an empty List.
	Complete bool
}

// Commands reads the script.
func (s *Script) Commands() Commands {
	var filledIn []span
	for _, p := range s.pieces {
		if p.kind == filled {
			filledIn = append(filledIn, span{p.start, p.end})
		}
	}
	return readCommands(s.Text, filledIn)
}

// Range returns where the file has a command.
func (s *Script) Range(c Command) (syntax.Range, bool) { return s.place(c.Start, c.End) }

// maxShellDepth bounds how deep a script may nest.
const maxShellDepth = 100

// builtins are the commands and reserved words that bash has itself.
var builtins = wordSet(`. : [ alias bg bind break builtin caller cd command compgen complete compopt
	continue coproc declare dirs disown echo enable eval exec exit export false fc fg getopts hash
	help history jobs kill let local logout mapfile popd printf pushd pwd read readarray readonly
	return set shift shopt source suspend test times trap true type typeset ulimit umask unalias
	unset wait`)

// closers end a list of commands. Nothing else may start with them.
var closers = wordSet("then elif else fi do done esac }")

// openers start a compound command.
var openers = wordSet("if while until for select case {")

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

var (
	program    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^\]]*\])?\+?=`)
	pathName   = regexp.MustCompile(`\bPATH\b`)
	duration   = regexp.MustCompile(`^[0-9.]+[smhd]?$`)
	redirect   = regexp.MustCompile(`^(?:[0-9]*(?:<<<|<<-|<<|<>|<&|>&|>>|>\||<|>)|&>>|&>)`)
)

type span struct{ start, end int }

// word is one word of a command. It is plain if it has no quotes and no expansions.
type word struct {
	span
	plain bool
}

type heredoc struct {
	end  string
	tabs bool // <<-
}

type commandReader struct {
	text   string
	i, end int
	filled []span // in order
	docs   []heredoc
	depth  int
	bad    bool // the script is not understood
	out    Commands
}

func readCommands(text string, filled []span) Commands {
	r := &commandReader{text: text, end: len(text), filled: filled}
	r.out = Commands{Defined: map[string]bool{}, Optional: map[string]bool{}, Complete: !pathName.MatchString(text)}
	if r.list() != "" || len(r.docs) > 0 {
		r.fail()
	}
	if r.bad {
		return Commands{}
	}
	slices.SortFunc(r.out.List, func(a, b Command) int { return cmp.Compare(a.Start, b.Start) })
	if r.out.Defined["command_not_found_handle"] {
		r.out.Complete = false
	}
	return r.out
}

// fail gives up. The end of the text then ends every loop.
func (r *commandReader) fail() { r.bad, r.i, r.docs = true, r.end, nil }

func (r *commandReader) at(s string) bool { return strings.HasPrefix(r.text[r.i:r.end], s) }

func (r *commandReader) take(s string) bool {
	if !r.at(s) {
		return false
	}
	r.i += len(s)
	return true
}

func (r *commandReader) expect(s string) {
	if !r.take(s) {
		r.fail()
	}
}

// enter counts a level of nesting and reports whether there may be more.
func (r *commandReader) enter() bool {
	r.depth++
	if r.depth > maxShellDepth {
		r.fail()
	}
	return !r.bad
}

func (r *commandReader) leave() { r.depth-- }

// blanks skips to the next word or operator of the line.
func (r *commandReader) blanks() {
	for r.i < r.end {
		switch {
		case r.text[r.i] == ' ' || r.text[r.i] == '\t':
			r.i++
		case r.at("\\\n"):
			r.i += 2
		case r.text[r.i] == '#':
			start := r.i
			for r.i < r.end && r.text[r.i] != '\n' {
				r.i++
			}
			if r.hasFilled(span{start, r.i}) { // its second line is no comment
				r.out.Complete = false
			}
		default:
			return
		}
	}
}

// lines skips to the next word or operator.
func (r *commandReader) lines() {
	for r.blanks(); r.i < r.end && r.text[r.i] == '\n'; r.blanks() {
		r.newline()
	}
}

// newline skips the end of a line, and the here documents that begin after it.
func (r *commandReader) newline() {
	r.i++
	for _, doc := range r.docs {
		for {
			if r.i >= r.end {
				r.fail()
				return
			}
			line, _, _ := strings.Cut(r.text[r.i:r.end], "\n")
			r.i = min(r.i+len(line)+1, r.end)
			if doc.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.end {
				break
			}
		}
	}
	r.docs = nil
}

func delimits(c byte) bool { return strings.IndexByte(" \t\n;&|()<>", c) >= 0 }

// reserved returns the reserved word at the present place, or "". It is not skipped.
func (r *commandReader) reserved() string {
	end := r.i
	for end < r.end && !delimits(r.text[end]) && end-r.i < len("function")+1 {
		end++
	}
	name := r.text[r.i:end]
	if closers[name] || openers[name] || name == "function" || name == "[[" || name == "!" || name == "time" || name == "coproc" {
		if !r.hasFilled(span{r.i, end}) {
			return name
		}
	}
	return ""
}

// list reads commands up to a word or sign that ends them, which it returns and leaves.
func (r *commandReader) list() (end string) {
	if !r.enter() {
		return ""
	}
	defer r.leave()
	for {
		r.lines()
		switch {
		case r.i >= r.end:
			return ""
		case r.at(")"):
			return ")"
		case r.at(";;"), r.at(";&"):
			return ";;"
		}
		if name := r.reserved(); closers[name] {
			return name
		}
		r.andOr()
		r.blanks()
		switch {
		case r.i >= r.end, r.text[r.i] == '\n', r.at(")"), r.at(";;"), r.at(";&"):
		case r.text[r.i] == ';', r.text[r.i] == '&':
			r.i++
		default:
			r.fail()
		}
	}
}

// andOr reads pipelines with && and || between them.
func (r *commandReader) andOr() {
	first := len(r.out.List)
	for {
		r.pipeline()
		r.blanks()
		if r.take("||") {
			for _, c := range r.out.List[first:] {
				r.out.Optional[c.Name] = true
			}
		} else if !r.take("&&") {
			return
		}
		r.lines()
	}
}

func (r *commandReader) pipeline() {
	for {
		for name := r.reserved(); name == "!" || name == "time"; name = r.reserved() {
			r.i += len(name)
			r.blanks()
			if name == "time" && r.take("-p") {
				r.blanks()
			}
		}
		r.command()
		r.blanks()
		if r.at("||") || !r.take("|") {
			return
		}
		r.take("&")
		r.lines()
	}
}

func (r *commandReader) command() {
	if r.i >= r.end {
		r.fail()
		return
	}
	if r.compound() {
		for r.blanks(); r.redirection(); r.blanks() {
		}
		return
	}
	r.simple()
}

// until reads commands up to one of the words, and skips it.
func (r *commandReader) until(words ...string) string {
	end := r.list()
	if end == "" || !slices.Contains(words, end) {
		r.fail()
		return ""
	}
	r.i += len(end)
	return end
}

// compound reads a command that has others in it. It reports false if there is none.
func (r *commandReader) compound() bool {
	switch {
	case r.take("(("):
		r.arithmetic()
		return true
	case r.take("("):
		r.until(")")
		return true
	}
	name := r.reserved()
	switch name {
	case "":
		return false
	case "[[":
		r.i += 2
		r.condition()
	case "{":
		r.i++
		r.until("}")
	case "if":
		r.i += 2
		r.until("then")
		for end := "elif"; end == "elif"; {
			if end = r.until("elif", "else", "fi"); end == "elif" {
				r.until("then")
			} else if end == "else" {
				r.until("fi")
			}
		}
	case "while", "until":
		r.i += len(name)
		r.until("do")
		r.until("done")
	case "for", "select":
		r.i += len(name)
		r.loop()
	case "case":
		r.i += 4
		r.cases()
	case "function":
		r.i += len(name)
		r.blanks()
		w := r.word()
		r.blanks()
		if r.take("(") {
			r.blanks()
			r.expect(")")
		}
		r.define(w)
	default:
		r.fail()
	}
	return true
}

// define reads the body of the function with this name.
func (r *commandReader) define(name word) {
	if !name.plain || r.hasFilled(name.span) {
		r.fail()
		return
	}
	r.out.Defined[r.text[name.start:name.end]] = true
	r.lines()
	if !r.enter() {
		return
	}
	defer r.leave()
	if r.i >= r.end || !r.compound() {
		r.fail()
	}
}

// loop reads what follows `for`.
func (r *commandReader) loop() {
	r.blanks()
	if r.take("((") {
		r.arithmetic()
		r.blanks()
	} else {
		if w := r.word(); w.start == w.end {
			r.fail()
		}
		r.lines()
		if r.at("in") && r.i+2 < r.end && delimits(r.text[r.i+2]) {
			r.i += 2
			for r.blanks(); r.i < r.end && !delimits(r.text[r.i]); r.blanks() {
				r.word()
			}
		}
	}
	r.take(";")
	r.lines()
	r.expect("do")
	r.until("done")
}

// cases reads what follows `case`.
func (r *commandReader) cases() {
	r.blanks()
	r.word()
	r.lines()
	r.expect("in")
	for !r.bad {
		r.lines()
		if r.reserved() == "esac" {
			r.i += 4
			return
		}
		r.take("(")
		for {
			r.blanks()
			if w := r.word(); w.start == w.end {
				r.fail()
			}
			r.blanks()
			if !r.take("|") {
				break
			}
		}
		r.expect(")")
		if r.until(";;", "esac") == "esac" {
			return
		}
		r.take("&") // of ;;&
	}
}

// condition skips the rest of a [[ ]].
func (r *commandReader) condition() {
	for {
		for r.i < r.end && delimits(r.text[r.i]) {
			r.i++
		}
		if r.i >= r.end {
			r.fail()
			return
		}
		if r.at("]]") && (r.i+2 == r.end || delimits(r.text[r.i+2])) {
			r.i += 2
			return
		}
		r.word()
	}
}

// arithmetic skips the rest of a (( )).
func (r *commandReader) arithmetic() {
	for depth := 0; r.i < r.end; {
		switch r.text[r.i] {
		case '(':
			depth++
			r.i++
		case ')':
			if depth == 0 {
				r.expect("))")
				return
			}
			depth--
			r.i++
		case '\'', '\\':
			r.fail()
		case '"', '$', '`':
			r.part(false)
		default:
			r.i++
		}
	}
	r.fail()
}

// simple reads a command with its arguments.
func (r *commandReader) simple() {
	start := r.i
	var words []word
	for r.blanks(); r.i < r.end; r.blanks() {
		if r.redirection() {
			continue
		}
		if c := r.text[r.i]; delimits(c) && !r.at("<(") && !r.at(">(") {
			if c != '(' || len(words) != 1 || !words[0].plain {
				break
			}
			r.i++
			r.blanks()
			r.expect(")")
			r.define(words[0])
			return
		}
		at := r.i
		w := r.word()
		if r.bad {
			return
		}
		assigned := assignment.FindString(r.text[w.start:w.end])
		if assigned != "" && r.at("(") && len(assigned) == w.end-w.start {
			r.i++
			r.array()
		}
		if assigned != "" && len(words) == 0 {
			if r.hasFilled(span{at, at + len(assigned)}) {
				r.out.Complete = false
			}
			continue
		}
		words = append(words, w)
	}
	if r.i == start {
		r.fail()
	}
	r.run(words)
}

// array skips the rest of the elements in ( ).
func (r *commandReader) array() {
	for r.lines(); r.i < r.end && r.text[r.i] != ')'; r.lines() {
		if w := r.word(); w.start == w.end {
			r.fail()
		}
	}
	r.expect(")")
}

// run notes the program that words start, and those that this one starts in turn.
func (r *commandReader) run(words []word) {
	for len(words) > 0 && !r.bad {
		w, text := words[0], r.text[words[0].start:words[0].end]
		if r.hasFilled(w.span) {
			// In quotes it is one word, and in front of a slash a part of a path. Else
			// it can be any code.
			if after := r.filledEnd(w.start); text[0] != '"' && (after >= w.end || r.text[after] != '/') {
				r.out.Complete = false
			}
			return
		}
		if !w.plain || !program.MatchString(text) && !builtins[text] {
			return
		}
		if !builtins[text] {
			r.out.List = append(r.out.List, Command{text, w.start, w.end})
		}
		words = words[1:]
		next := func(i int) string {
			if i < len(words) && words[i].plain && !r.hasFilled(words[i].span) {
				return r.text[words[i].start:words[i].end]
			}
			return ""
		}
		switch text {
		case ".", "source", "eval", "alias", "unalias", "enable":
			r.out.Complete = false
			return
		case "shopt", "set":
			for i := range words {
				if arg := next(i); arg == "expand_aliases" || arg == "keyword" || arg == "" || text == "set" && arg[0] == '-' && strings.Contains(arg, "k") {
					r.out.Complete = false
				}
				if next(i) == "--" {
					break
				}
			}
			return
		case "export", "declare", "typeset", "local", "readonly":
			for _, arg := range words {
				name := assignment.FindString(r.text[arg.start:arg.end])
				if r.hasFilled(span{arg.start, arg.start + len(name)}) || name == "" && (!arg.plain || r.hasFilled(arg.span)) {
					r.out.Complete = false // it can be PATH
				}
			}
			return
		case "type", "hash", "which":
			r.test(words)
			return
		case "command":
			if arg := next(0); strings.HasPrefix(arg, "-") && arg != "-p" {
				r.test(words)
				return
			} else if arg == "-p" {
				return
			}
		case "builtin", "exec", "nohup":
			if strings.HasPrefix(next(0), "-") {
				return
			}
		case "env":
			for len(words) > 0 && assignment.MatchString(r.text[words[0].start:words[0].end]) {
				words = words[1:]
			}
			if strings.HasPrefix(next(0), "-") {
				return
			}
		case "timeout":
			if !duration.MatchString(next(0)) {
				return
			}
			words = words[1:]
		case "xargs":
			for arg := next(0); arg == "-0" || arg == "-r" || arg == "-0r" || arg == "-r0" || arg == "-t"; arg = next(0) {
				words = words[1:]
			}
			if strings.HasPrefix(next(0), "-") {
				return
			}
		default:
			return
		}
	}
}

// test notes the names that a script looks for.
func (r *commandReader) test(words []word) {
	for _, w := range words {
		if !w.plain || r.hasFilled(w.span) {
			r.out.Complete = false // it can be any name
		}
		r.out.Optional[r.text[w.start:w.end]] = true
	}
}

// redirection skips one. It reports false if there is none.
func (r *commandReader) redirection() bool {
	if r.i >= r.end {
		return false
	}
	// A match is short unless there are many digits.
	if c := r.text[r.i]; c != '<' && c != '>' && c != '&' && (c < '0' || c > '9') {
		return false
	}
	op := redirect.FindString(r.text[r.i:r.end])
	if op == "" {
		return false
	}
	sign := strings.TrimLeft(op, "0123456789")
	if after := r.i + len(op); (sign == "<" || sign == ">") && after < r.end && r.text[after] == '(' {
		return false // <( ) is a word
	}
	r.i += len(op)
	r.blanks()
	w := r.word()
	if w.start == w.end {
		r.fail()
		return true
	}
	if sign == "<<" || sign == "<<-" {
		end := r.text[w.start:w.end]
		if r.hasFilled(w.span) || strings.ContainsAny(end, "$`") {
			r.fail()
			return true
		}
		r.docs = append(r.docs, heredoc{strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(end), sign == "<<-"})
	}
	return true
}

// word reads a word. Nothing is one that ends where it starts.
func (r *commandReader) word() word {
	w := word{span: span{r.i, r.i}, plain: true}
	for r.i < r.end {
		switch c := r.text[r.i]; {
		case r.at("<(") || r.at(">("):
			w.plain = false
			r.i++
			r.substitution()
		case delimits(c):
			w.end = r.i
			return w
		case c == '\\' || c == '\'' || c == '"' || c == '$' || c == '`':
			w.plain = false
			r.part(false)
		default:
			r.i++
		}
	}
	w.end = r.i
	return w
}

// part skips the quoted text, escape or expansion that begins here.
func (r *commandReader) part(quoted bool) {
	switch c := r.text[r.i]; c {
	case '\\':
		if r.i += 2; r.i > r.end {
			r.fail()
		}
	case '\'':
		n := strings.IndexByte(r.text[r.i+1:r.end], '\'')
		if n < 0 {
			r.fail()
			return
		}
		r.i += n + 2
	case '"':
		if !r.enter() {
			return
		}
		defer r.leave()
		for r.i++; r.i < r.end; {
			switch r.text[r.i] {
			case '"':
				r.i++
				return
			case '\\', '$', '`':
				r.part(true)
			default:
				r.i++
			}
		}
		r.fail()
	case '`':
		r.i++
		n := strings.IndexByte(r.text[r.i:r.end], '`')
		if n < 0 || strings.IndexByte(r.text[r.i:r.i+n], '\\') >= 0 || len(r.docs) > 0 {
			r.fail()
			return
		}
		end := r.end
		r.end = r.i + n
		if r.list() != "" || len(r.docs) > 0 {
			r.fail()
		}
		if r.end = end; r.bad {
			r.i = end
			return
		}
		r.i++
	case '$':
		r.i++
		switch {
		case r.take("(("):
			if r.enter() {
				r.arithmetic()
				r.leave()
			}
		case r.at("("):
			r.substitution()
		case r.take("{"):
			r.parameter(quoted)
		case r.at("'") && !quoted:
			for r.i++; r.i < r.end && r.text[r.i] != '\''; r.i++ {
				if r.text[r.i] == '\\' {
					r.i++
				}
			}
			r.expect2("'")
		}
	}
}

// expect2 is expect for a place that can be behind the end.
func (r *commandReader) expect2(s string) {
	if r.i >= r.end {
		r.fail()
		return
	}
	r.expect(s)
}

// substitution reads the commands in ( ).
func (r *commandReader) substitution() {
	r.i++
	docs := r.docs
	r.docs = nil
	r.until(")")
	if len(r.docs) > 0 {
		r.fail()
	}
	if !r.bad {
		r.docs = docs
	}
}

// parameter skips the rest of a ${ }.
func (r *commandReader) parameter(quoted bool) {
	if !r.enter() {
		return
	}
	defer r.leave()
	for r.i < r.end {
		switch r.text[r.i] {
		case '}':
			r.i++
			return
		case '\'':
			if quoted { // it depends on the operator whether this quotes
				r.fail()
				return
			}
			r.part(quoted)
		case '\\', '"', '$', '`':
			r.part(quoted)
		default:
			r.i++
		}
	}
	r.fail()
}

// hasFilled reports whether a ${...} of Nix is in s.
func (r *commandReader) hasFilled(s span) bool {
	i, _ := slices.BinarySearchFunc(r.filled, s.start, func(f span, start int) int { return cmp.Compare(f.end, start+1) })
	return i < len(r.filled) && r.filled[i].start < s.end
}

// filledEnd returns where the first ${...} of Nix after start ends.
func (r *commandReader) filledEnd(start int) int {
	i, _ := slices.BinarySearchFunc(r.filled, start, func(f span, start int) int { return cmp.Compare(f.end, start+1) })
	return r.filled[i].end
}
