// Package symbols lists the names that a file gives to attributes and variables,
// and keeps small signatures that tell which files can have a name.
package symbols

import (
	"bytes"
	"context"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Symbol is one name that a source defines.
type Symbol struct {
	Name       []byte // the whole attribute path as written; part of the source
	Start, End int    // the bytes of its first segment
	Variable   bool   // bound by let
}

// cancelEvery is how many tokens Scan reads between two looks at its context.
const cancelEvery = 4096

// Scan calls add with the symbols of src, which must be free of syntax errors. It
// finds what scopes finds in the tree, but reads only tokens: that takes a small
// part of the time and hardly any memory. It returns false when it met something
// that only the tree can answer. The symbols it added until then mean nothing.
func Scan(ctx context.Context, src []byte, add func(Symbol)) (sure bool, err error) {
	s := scanner{src: src, add: add, frames: make([]frame, 1, 32)}
	lexer := syntax.NewLexer(src)
	for n := 0; ; n++ {
		if n%cancelEvery == 0 && ctx.Err() != nil {
			return false, ctx.Err()
		}
		tok, ok := lexer.Next()
		if !ok {
			return len(s.frames) == 1 && !s.afterLet, nil
		}
		if tok.Kind != syntax.TokenComment && !s.token(tok) {
			return false, nil
		}
	}
}

// frame is an open bracket, let or interpolation.
type frame struct {
	// kind is the bracket: '(', '[', '{' for a set, 'l' for the bindings of a
	// let, 'f' for the arguments of a function, '$' for an interpolation, and 0
	// for the file.
	kind  byte
	state state
	plain bool // a set without rec, whose inherits are attributes
	seen  bool // a set in which an entry has ended
	// semicolons counts the `with` and `assert` whose semicolon is to come.
	semicolons int
	// code is whether an interpolation holds more than a string.
	code bool

	// The name being read, in the states name and inherit.
	first, firstEnd int // its first segment
	last            int // the end of what was read of it
	segments        int
	quoted          bool // inside the quotes of a segment
	computed        bool // the first segment depends on a value
	odd             bool // the first segment is a name that has to be decoded
}

type state byte

const (
	value   state = iota // in an expression
	name                 // before or in the name of a binding
	inherit              // in the names of an inherit
)

type scanner struct {
	src                []byte
	add                func(Symbol)
	frames             []frame
	afterLet, afterRec bool
}

func (s *scanner) push(f frame) bool {
	s.frames = append(s.frames, f)
	return true
}

// pop closes the innermost frame, which ends at at, if it is of this kind.
func (s *scanner) pop(kind byte, at int) bool {
	last := len(s.frames) - 1
	closed := s.frames[last]
	if closed.kind != kind || closed.semicolons > 0 {
		return false
	}
	s.frames = s.frames[:last]
	top := &s.frames[last-1]
	if kind == '(' {
		top.code = top.code || closed.code
	}
	if kind == '$' && top.state != value && !top.quoted {
		if top.segments == 1 {
			top.computed, top.odd = closed.code, !closed.code
		}
		return s.end(top, at)
	}
	return true
}

// token takes the next token. It returns false when the source is not what it
// expects.
func (s *scanner) token(tok syntax.Token) bool {
	text := s.src[tok.Start:tok.End]
	if s.afterLet {
		s.afterLet = false
		if tok.Kind == syntax.TokenPunct && text[0] == '{' {
			return s.push(frame{kind: '{', state: name})
		}
		s.push(frame{kind: 'l', state: name})
	}
	top := &s.frames[len(s.frames)-1]
	if top.state != value {
		return s.nameToken(top, tok, text)
	}

	afterRec := s.afterRec
	s.afterRec = false
	switch tok.Kind {
	case syntax.TokenStringOpen, syntax.TokenStringText, syntax.TokenStringClose:
		return true
	case syntax.TokenInterpOpen:
		top.code = true
		return s.push(frame{kind: '$'})
	case syntax.TokenInterpClose:
		return s.pop('$', tok.End)
	case syntax.TokenIdent:
		top.code = true
		switch string(text) {
		case "let":
			s.afterLet = true
		case "rec":
			s.afterRec = true
		case "with", "assert":
			top.semicolons++
		case "in", "inherit":
			return false
		}
		return true
	case syntax.TokenPunct:
		if len(text) == 1 {
			switch text[0] {
			case '(':
				return s.push(frame{kind: '('})
			case ')':
				return s.pop('(', tok.End)
			case '[':
				top.code = true
				return s.push(frame{kind: '['})
			case ']':
				return s.pop('[', tok.End)
			case '{':
				top.code = true
				return s.push(frame{kind: '{', state: name, plain: !afterRec})
			case '}':
				return s.pop('f', tok.End)
			case ';':
				if top.semicolons > 0 {
					top.semicolons--
					return true
				}
				if top.kind != '{' && top.kind != 'l' {
					return false
				}
				*top = frame{kind: top.kind, state: name, plain: top.plain, seen: true}
				return true
			}
		}
	}
	top.code = true
	return true
}

// nameToken takes a token where top expects a name.
func (s *scanner) nameToken(top *frame, tok syntax.Token, text []byte) bool {
	fresh := top.state == name && top.segments == 0
	switch tok.Kind {
	case syntax.TokenIdent:
		if fresh && string(text) == "inherit" {
			top.state = inherit
			return true
		}
		if fresh && string(text) == "in" {
			return s.pop('l', tok.End)
		}
		top.begin(tok.Start)
		return s.end(top, tok.End)
	case syntax.TokenStringOpen:
		top.begin(tok.Start)
		top.quoted = true
		return len(text) == 1
	case syntax.TokenStringText:
		if top.segments == 1 {
			top.computed = top.computed || bytes.IndexByte(text, '\r') >= 0
			top.odd = top.odd || bytes.IndexByte(text, '\\') >= 0 || bytes.Contains(text, []byte("$$"))
		}
		return true
	case syntax.TokenStringClose:
		top.quoted = false
		return s.end(top, tok.End)
	case syntax.TokenInterpOpen:
		if top.quoted {
			top.computed = top.computed || top.segments == 1
		} else {
			top.begin(tok.Start)
		}
		return s.push(frame{kind: '$'})
	case syntax.TokenPunct:
	default:
		return false
	}
	if len(text) != 1 {
		// Only `...` can follow a brace here, in the arguments of a function.
		return fresh && string(text) == "..." && top.arguments()
	}
	if top.state == inherit {
		switch text[0] {
		case '(':
			return top.last == 0 && s.push(frame{kind: '('})
		case ';':
			*top = frame{kind: top.kind, state: name, plain: top.plain, seen: true}
			return true
		}
		return false
	}
	switch text[0] {
	case '.':
		return !fresh
	case '=':
		if fresh || top.odd && !top.computed {
			return false
		}
		if !top.computed {
			s.add(Symbol{s.src[top.first:top.last], top.first, top.firstEnd, top.kind == 'l'})
		}
		top.state = value
		return true
	case '}':
		// Also the end of `{ }:` and `{ a }:`, which hold no bindings either.
		return top.kind == '{' && (fresh || !top.seen && top.segments == 1) && s.pop('{', tok.End)
	case ',', '?':
		return top.segments <= 1 && top.arguments()
	}
	return false
}

// begin starts a segment of the name.
func (f *frame) begin(start int) {
	if f.state == inherit {
		f.segments, f.computed, f.odd = 0, false, false
	}
	if f.segments++; f.segments == 1 {
		f.first = start
	}
}

// end finishes a segment, which in an inherit is a whole name.
func (s *scanner) end(f *frame, end int) bool {
	f.last = end
	if f.segments == 1 {
		f.firstEnd = end
	}
	if f.state != inherit || !f.plain || f.computed {
		return true
	}
	text := s.src[f.first:end]
	if text[0] == '"' {
		text = text[1 : len(text)-1]
	}
	if len(text) > 0 && !f.odd {
		s.add(Symbol{text, f.first, end, false})
	}
	return !f.odd
}

// arguments turns a set into the arguments of a function, where `,`, `?` or `...`
// shows what the brace began.
func (f *frame) arguments() bool {
	if f.kind != '{' || f.seen {
		return false
	}
	*f = frame{kind: 'f'}
	return true
}
