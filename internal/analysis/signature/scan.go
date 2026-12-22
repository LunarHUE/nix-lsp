// Package signature works out which function call surrounds a position, what the
// function's arguments are and which one the position is in.
//
// The call is read from tokens, because half-typed code makes the parser regroup
// text on both sides of the cursor. Only the text on the left decides which
// argument is current. The function itself is then looked up in a syntax tree.
package signature

import (
	"bytes"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Span is a range of bytes.
type Span struct{ Start, End int }

// Call is a function application with the cursor in one of its arguments.
type Call struct {
	Func Span
	// Args are the arguments before the current one.
	Args []Span
	// Set is the attribute set that is the current argument, if the cursor is in
	// one.
	Set *Set
	// Inside is set when the cursor is in braces below the current argument.
	Inside bool
}

// Set is an attribute set passed to a function.
type Set struct {
	// Attr is the first name of the binding the cursor is in, or "".
	Attr string
	// Naming is set while that name is being typed, or when a new one can start.
	Naming bool
	// Word is the name around the cursor when Naming is set. It may be empty.
	Word Span
	// Names are the attributes the set binds elsewhere.
	Names []string
	// Lambda is set when the argument is a function that returns the set.
	Lambda bool
}

// frame is one construct that is still open. Its kind is the byte that opens it:
// '(', '[', '{', '"', '\” or '$'. 'L' is a let binding list, 'B' the expression
// after its `in`, and 0 the file.
type frame struct {
	kind byte
	// ops are the operands of the application being read. more is set when the
	// next token continues the last one.
	ops  []Span
	more bool
	// direct is set while the next operand would be the frame's own value, and
	// lambda once a function header came before it.
	direct, lambda bool
	// pending holds what each open `with`, `assert` and `if` still needs.
	pending []string
	// value is set between a binding's `=` and its `;`, and inherit from the
	// keyword to the `;`.
	value, inherit bool
	// formals is set once the braces can only be a function header.
	formals bool
	attr    []string
	names   []string
}

// binds reports whether the frame is a list of bindings.
func (f *frame) binds() bool { return f.kind == '{' || f.kind == 'L' }

func (f *frame) naming() bool { return f.binds() && !f.value && !f.inherit }

// operands reports whether applications are read here. List elements are not
// applied to each other.
func (f *frame) operands() bool {
	switch f.kind {
	case 0, '(', 'B', '$':
		return true
	}
	return f.binds() && f.value
}

func (f *frame) operand(start, end int) {
	if !f.operands() {
		return
	}
	if f.more && len(f.ops) > 0 {
		f.ops[len(f.ops)-1].End = end
	} else {
		f.ops = append(f.ops, Span{start, end})
	}
	f.more = false
}

// closed ends the last operand, which is a construct that just closed.
func (f *frame) closed(end int) {
	if f.operands() && len(f.ops) > 0 {
		f.ops[len(f.ops)-1].End = end
	}
}

func (f *frame) reset() { f.ops, f.more = nil, false }

func (f *frame) nextBinding() {
	f.reset()
	f.attr, f.value, f.inherit, f.pending = nil, false, false, nil
}

// What completes a construct that lacks its keyword.
const (
	needSemicolon = "; null"
	needThen      = " then null else null"
	needElse      = " else null"
)

// head reports whether the next `;` ends a `with` or `assert` head.
func (f *frame) head() bool {
	n := len(f.pending)
	return n > 0 && f.pending[n-1] == needSemicolon
}

// rest returns what the frame's open keywords need.
func (f *frame) rest() string {
	text := ""
	for i := len(f.pending) - 1; i >= 0; i-- {
		text += f.pending[i]
	}
	return text
}

// bindingText returns what ends the binding that is being typed.
func (f *frame) bindingText() string {
	switch {
	case f.value || f.inherit:
		return ";"
	case len(f.attr) > 0:
		return " = null;"
	}
	return ""
}

// endText returns what closes the frame.
func (f *frame) endText() string {
	text := f.rest()
	switch f.kind {
	case '(':
		return text + ")"
	case '[':
		return "]"
	case '"':
		return "\""
	case '\'':
		return "''"
	case '$':
		return text + "}"
	case '{':
		return text + f.bindingText() + " }"
	case 'L':
		return text + f.bindingText() + " in null"
	}
	return text
}

// operandText returns a placeholder when the code before the cursor needs an
// expression or a name to go on.
func (s *scanner) operandText(src []byte, offset int) string {
	f := s.top()
	last := string(src[s.last.Start:s.last.End])
	if s.last.Kind == syntax.TokenPunct && last == "." {
		return "x"
	}
	if f.more && s.last.End == offset && last == "/" {
		return "x"
	}
	if !f.operands() || len(f.ops) > 0 && last != "or" {
		return ""
	}
	if f.kind == '(' || f.kind == '$' || f.kind == 0 && s.last.End > 0 || f.kind == 'B' || f.value {
		return " null"
	}
	return ""
}

type scanner struct {
	src   []byte
	stack []*frame
	last  syntax.Token // the last one that is not a comment
	// comment is set when the text ends inside a comment.
	comment bool
}

// scan reads src[:end].
func scan(src []byte, end int) *scanner {
	s := &scanner{src: src, stack: []*frame{{direct: true}}}
	for _, tok := range syntax.Lex(src[:end]) {
		if tok.Kind == syntax.TokenComment {
			text := src[tok.Start:tok.End]
			s.comment = tok.End == end && (text[0] == '#' || len(text) < 4 || !bytes.HasSuffix(text, []byte("*/")))
			continue
		}
		s.token(tok)
		s.last = tok
	}
	return s
}

func (s *scanner) top() *frame { return s.stack[len(s.stack)-1] }

func (s *scanner) text(sp Span) string { return string(s.src[sp.Start:sp.End]) }

func (s *scanner) push(kind byte, tok syntax.Token) {
	s.top().operand(tok.Start, tok.End)
	s.stack = append(s.stack, &frame{kind: kind, direct: true})
}

// find returns the innermost open frame of a kind, or 0. A bracket never closes
// across a brace or a string.
func (s *scanner) find(kind byte) int {
	for i := len(s.stack) - 1; i > 0; i-- {
		switch s.stack[i].kind {
		case kind:
			return i
		case '{', '$', '"', '\'':
			if kind == '(' || kind == '[' || kind == 'L' {
				return 0
			}
		}
	}
	return 0
}

func (s *scanner) pop(kind byte, end int) {
	if i := s.find(kind); i > 0 {
		s.stack = s.stack[:i]
		s.top().closed(end)
	}
}

func (s *scanner) token(tok syntax.Token) {
	f := s.top()
	text := string(s.src[tok.Start:tok.End])
	afterDot := s.last.End > 0 && s.src[s.last.End-1] == '.' && s.last.Kind == syntax.TokenPunct
	name := func(segment string) {
		switch {
		case f.inherit:
			f.attr = []string{segment}
			f.names = append(f.names, segment)
		case afterDot:
			f.attr = append(f.attr, segment)
		default:
			f.attr = []string{segment}
		}
	}

	switch tok.Kind {
	case syntax.TokenStringOpen:
		s.push(text[0], tok)
	case syntax.TokenStringText:
		if len(s.stack) > 1 && !s.stack[len(s.stack)-2].operands() && s.stack[len(s.stack)-2].binds() {
			f = s.stack[len(s.stack)-2]
			afterDot = false
			name(text)
		}
	case syntax.TokenStringClose:
		if len(s.stack) > 1 {
			s.stack = s.stack[:len(s.stack)-1]
			s.top().closed(tok.End)
		}
	case syntax.TokenInterpOpen:
		if tok.Start == s.last.End && s.last.Kind == syntax.TokenPath {
			f.more = true
		}
		if f.naming() {
			name("")
		}
		s.push('$', tok)
	case syntax.TokenInterpClose:
		s.pop('$', tok.End)
		// The rest of an interpolated path follows at once.
		if tok.End < len(s.src) && s.src[tok.End] == '/' {
			s.top().more = true
		}
	case syntax.TokenIdent:
		if !f.naming() && !f.inherit {
			s.ident(f, tok, text)
			return
		}
		switch {
		case text == "in" && f.kind == 'L' && !afterDot:
			s.body(len(s.stack) - 1)
		case text == "inherit" && !afterDot:
			f.inherit = true
		default:
			name(text)
		}
	case syntax.TokenPunct:
		s.punct(f, tok, text)
	default:
		f.operand(tok.Start, tok.End)
	}
}

// body turns the let at i into the expression after its `in`.
func (s *scanner) body(i int) {
	s.stack = s.stack[:i+1]
	s.stack[i] = &frame{kind: 'B', direct: true}
}

func (s *scanner) ident(f *frame, tok syntax.Token, text string) {
	if f.more && text != "or" {
		f.operand(tok.Start, tok.End) // an attribute may be called `then`
		return
	}
	switch text {
	case "rec":
		f.operand(tok.Start, tok.End)
		f.more = true
	case "or":
		if len(f.ops) > 0 {
			f.more = true
		}
	case "let":
		s.push('L', tok)
	case "in":
		if i := s.find('L'); i > 0 {
			s.body(i)
		}
	case "with", "assert":
		f.reset()
		f.pending = append(f.pending, needSemicolon)
		f.direct = false
	case "if":
		f.reset()
		f.pending = append(f.pending, needThen)
		f.direct = false
	case "then", "else":
		f.reset()
		if n := len(f.pending); n > 0 {
			f.pending = f.pending[:n-1]
		}
		if text == "then" {
			f.pending = append(f.pending, needElse)
		}
		f.direct = true
	default:
		f.operand(tok.Start, tok.End)
	}
}

func (s *scanner) punct(f *frame, tok syntax.Token, text string) {
	switch text {
	case "{", "(", "[":
		s.push(text[0], tok)
	case "}":
		s.pop('{', tok.End)
	case ")":
		s.pop('(', tok.End)
	case "]":
		s.pop('[', tok.End)
	case ";":
		for f.kind == 'B' && !f.head() {
			s.stack = s.stack[:len(s.stack)-1]
			f = s.top()
			f.closed(s.last.End)
		}
		if f.head() {
			f.reset()
			f.pending = f.pending[:len(f.pending)-1]
			f.direct = true
		} else if f.binds() {
			f.nextBinding()
		} else {
			f.reset()
		}
	case "=":
		if !f.binds() {
			f.reset()
			f.direct = false
			return
		}
		if !f.naming() {
			// The previous binding lacks its ';', so its value ran into this
			// binding's name.
			var attr []string
			if n := len(f.ops); n > 0 {
				attr = strings.Split(s.text(f.ops[n-1]), ".")
			}
			f.nextBinding()
			f.attr = attr
		}
		if len(f.attr) > 0 {
			f.names = append(f.names, f.attr[0])
		}
		f.value, f.direct = true, true
	case ",":
		if f.kind == '{' {
			f.nextBinding()
			f.formals = true
		}
	case "?":
		if f.naming() {
			f.value, f.formals = true, true
		}
		f.reset()
		f.direct = false
	case "...":
		f.formals = f.kind == '{'
	case ".":
		// A dot after a space starts a path that is still being typed, unless a
		// name follows.
		if tok.Start > s.last.End && !(tok.End < len(s.src) && isLetter(s.src[tok.End])) {
			f.operand(tok.Start, tok.End)
		}
		f.more = len(f.ops) > 0
	case "/":
		if f.more && tok.Start == s.last.End {
			f.operand(tok.Start, tok.End)
			f.more = true
			return
		}
		f.reset()
		f.direct = false
	case ":", "@":
		f.reset()
		f.lambda = f.lambda || f.direct
	case "//":
		f.reset()
	default:
		f.reset()
		f.direct = false
	}
}

func isLetter(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// CallsAt returns the calls that have offset inside one of their arguments,
// innermost first. It returns nothing in a comment.
func CallsAt(src []byte, offset int) []Call {
	s := scan(src, offset)
	if s.comment {
		return nil
	}
	var calls []Call
	inside := false
	for i := len(s.stack) - 1; i >= 0; i-- {
		f := s.stack[i]
		if f.kind == '\'' {
			break // an indented string holds a script, not an argument
		}
		ops := f.ops
		// The last operand is the current one while the cursor touches it.
		if n := len(ops); n > 0 && (i < len(s.stack)-1 || f.more || ops[n-1].End == offset) {
			ops = ops[:n-1]
		}
		if len(ops) > 0 {
			calls = append(calls, Call{Func: ops[0], Args: ops[1:], Set: s.setArgument(i, offset), Inside: inside})
		}
		inside = inside || f.kind == '{'
	}
	return calls
}

// setArgument returns the set that is the whole value of the open operand of
// frame i, or nil.
func (s *scanner) setArgument(i, offset int) *Set {
	lambda := false
	for i++; i < len(s.stack); i++ {
		f := s.stack[i]
		switch f.kind {
		case '{':
			set := &Set{Lambda: lambda}
			if len(f.attr) > 0 {
				set.Attr = f.attr[0]
			}
			if i == len(s.stack)-1 {
				s.word(set, f, offset)
			}
			return set
		case '(', 'B':
			if !f.direct || len(f.ops) != 1 {
				return nil
			}
			lambda = lambda || f.lambda
		default:
			return nil
		}
	}
	return nil
}

// word fills in the name at offset and the other names of f.
func (s *scanner) word(set *Set, f *frame, offset int) {
	touching := s.last.Kind == syntax.TokenIdent && s.last.End == offset
	set.Names = f.names
	if f.inherit {
		if n := len(f.names); touching && n > 0 {
			set.Names = f.names[:n-1]
		}
		return
	}
	set.Naming = f.naming() && !f.formals && (len(f.attr) == 0 || len(f.attr) == 1 && touching)
	if !set.Naming {
		return
	}
	set.Word = Span{offset, offset}
	if touching && len(f.attr) == 1 {
		set.Word.Start = s.last.Start
	}
	set.Word.End = WordEnd(s.src, offset)
	set.Names = append(set.Names, namesFrom(s.src, set.Word.End)...)
}

// WordEnd returns where the name at offset ends.
func WordEnd(src []byte, offset int) int {
	for offset < len(src) && isNameByte(src[offset]) {
		offset++
	}
	return offset
}

func isNameByte(c byte) bool {
	return isLetter(c) || c >= '0' && c <= '9' || c == '-' || c == '\''
}

// namesFrom returns the names bound between offset, which is inside a set but
// outside its values, and the end of the set.
func namesFrom(src []byte, offset int) []string {
	var names []string
	depth, first, inherit := 0, "", false
	start := true
	for _, tok := range syntax.Lex(src[offset:]) {
		text := string(src[offset+tok.Start : offset+tok.End])
		switch tok.Kind {
		case syntax.TokenComment:
			continue
		case syntax.TokenStringOpen, syntax.TokenInterpOpen:
			depth++
			continue
		case syntax.TokenStringClose, syntax.TokenInterpClose:
			depth--
			continue
		case syntax.TokenStringText:
			if depth == 1 && start {
				first, start = text, false
			}
			continue
		}
		switch text {
		case "{", "(", "[":
			depth++
			continue
		case "}", ")", "]":
			if depth--; depth < 0 {
				return names
			}
			continue
		}
		if depth > 0 {
			continue
		}
		switch {
		case text == ";":
			first, start, inherit = "", true, false
		case text == "=":
			if first != "" {
				names = append(names, first)
			}
			first, start = "", false
		case tok.Kind != syntax.TokenIdent:
		case text == "inherit" && start:
			inherit, start = true, false
		case inherit:
			names = append(names, text)
		case start:
			first, start = text, false
		}
	}
	return names
}
