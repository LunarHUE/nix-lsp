package syntax

import "slices"

// level is one construct that is open while Around reads tokens.
type level struct {
	kind string // the token that opens it
	from int    // where its content starts
	last int    // where its last complete binding ends
	// plain is set for a set whose names no other code in the file can use. A set
	// below a let or rec may be used by its name.
	plain, named bool
	// heads counts the open `with` and `assert` heads, which have a ';' too.
	heads int
}

func (l *level) token(text string, end int) {
	switch {
	case text == "with" || text == "assert":
		l.heads++
	case text == ";" && l.heads > 0:
		l.heads--
	case text == ";":
		l.last = end
	}
}

// Around returns content with spaces in place of bindings that code at offset
// cannot use: the other bindings of the plain sets around it. Half-typed code is
// parsed several times to find what it means, and in a long file nearly all of it is
// such bindings. Everything else keeps its offset and line.
func Around(content []byte, offset int) []byte {
	tokens := Lex(content)
	split := slices.IndexFunc(tokens, func(tok Token) bool { return tok.Start >= offset })
	if split < 0 {
		split = len(tokens)
	}
	out := slices.Clone(content)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}

	open := []level{{}}
	previous := ""
	for _, tok := range tokens[:split] {
		if tok.Kind == TokenComment {
			continue
		}
		text := string(content[tok.Start:tok.End])
		top := &open[len(open)-1]
		switch opens, closes := bracket(tok, text); {
		case previous == ".":
			// An attribute may be called `let`.
			if opens && text != "let" {
				open = append(open, level{kind: text, from: tok.End, last: tok.End, named: top.named})
			}
		case opens:
			named := top.named || text == "let" || previous == "rec"
			open = append(open, level{kind: text, from: tok.End, last: tok.End, named: named, plain: text == "{" && !named})
		case closes:
			open = closeLevel(open, text)
		default:
			top.token(text, tok.End)
		}
		previous = text
	}
	open = open[1:]
	for _, l := range open {
		if l.plain {
			blank(l.from, l.last)
		}
	}

	// The code after offset closes the outer levels. The inner ones may still lack
	// their closing brackets.
	type rest struct{ from, to int }
	var rests []rest
	at := level{}
	if len(open) > 0 {
		at.heads = open[len(open)-1].heads
	}
	depth := 0
	for _, tok := range tokens[split:] {
		if tok.Kind == TokenComment {
			continue
		}
		text := string(content[tok.Start:tok.End])
		switch opens, closes := bracket(tok, text); {
		case opens:
			depth++
		case closes && depth > 0:
			depth--
		case closes:
			rests = append(rests, rest{at.from, tok.Start})
			at = level{}
			if i := len(open) - 1 - len(rests); i >= 0 {
				at.heads = open[i].heads
			}
		case depth == 0 && at.from == 0:
			// The first ';' ends the binding that offset is in.
			at.token(text, tok.End)
			at.from = at.last
		}
	}
	if len(rests) > len(open) {
		return out
	}
	for i, r := range rests {
		if r.from > 0 && open[len(rests)-1-i].plain {
			blank(r.from, r.to)
		}
	}
	return out
}

// bracket reports whether a token opens or closes a construct.
func bracket(tok Token, text string) (opens, closes bool) {
	switch tok.Kind {
	case TokenStringOpen, TokenInterpOpen:
		return true, false
	case TokenStringClose, TokenInterpClose:
		return false, true
	case TokenPunct:
		return text == "{" || text == "(" || text == "[", text == "}" || text == ")" || text == "]"
	case TokenIdent:
		return text == "let", text == "in"
	}
	return false, false
}

// closeLevel closes the innermost level that text ends, and those inside it. A
// bracket that has no partner is ignored.
func closeLevel(open []level, text string) []level {
	kind := map[string]string{"}": "{", ")": "(", "]": "[", "in": "let"}[text]
	for i := len(open) - 1; i > 0; i-- {
		if k := open[i].kind; k == kind || kind == "" || kind == "{" && k == "${" || k == text {
			return open[:i]
		} else if k == "{" && kind != "{" {
			break
		}
	}
	return open
}
