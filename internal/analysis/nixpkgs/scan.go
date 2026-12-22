package nixpkgs

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// scan.go finds a name in a large package list from its tokens, which takes about
// a tenth of the time of a syntax tree.

// An entry is one statement of an attribute set, without its ';'.
type entry []syntax.Token

// mainSet returns the entries of the attribute set with the most entries, which in
// a package list or library file is the set the file is about. Functions, let
// blocks and calls around it, and sets inside it, do not matter.
func mainSet(src []byte) []entry {
	type frame struct {
		let     bool // opened by let, closed by in
		skip    int  // with and assert whose ';' has not come yet
		start   int  // first token of the current entry
		entries []entry
	}
	var best []entry
	tokens := syntax.Lex(src)
	kept := tokens[:0]
	for _, t := range tokens {
		if t.Kind != syntax.TokenComment {
			kept = append(kept, t)
		}
	}
	tokens = kept

	stack := []frame{{}}
	push := func(let bool, start int) { stack = append(stack, frame{let: let, start: start}) }
	pop := func() {
		if len(stack) > 1 {
			stack = stack[:len(stack)-1]
		}
	}
	for i, t := range tokens {
		top := &stack[len(stack)-1]
		switch text := string(src[t.Start:t.End]); t.Kind {
		case syntax.TokenInterpOpen:
			push(false, i+1)
		case syntax.TokenInterpClose:
			pop()
		case syntax.TokenIdent:
			switch text {
			case "let":
				push(true, i+1)
			case "in":
				if top.let {
					pop()
				}
			case "with", "assert":
				top.skip++
			}
		case syntax.TokenPunct:
			switch text {
			case "{", "(", "[":
				push(false, i+1)
			case "}", ")", "]":
				if text == "}" && len(top.entries) > len(best) {
					best = top.entries
				}
				pop()
			case ";":
				if top.skip > 0 {
					top.skip--
					break
				}
				if !top.let {
					top.entries = append(top.entries, tokens[top.start:i])
				}
				top.start = i + 1
			}
		}
	}
	return best
}

// find returns the first entry that defines name, and the token range that spells
// it.
func find(src []byte, entries []entry, name string) (e entry, at span, ok bool) {
	for _, e := range entries {
		if at, ok := e.defines(src, name); ok {
			return e, at, true
		}
	}
	return nil, span{}, false
}

// span is a range of bytes.
type span struct{ start, end int }

// defines reports whether e binds or inherits name.
func (e entry) defines(src []byte, name string) (span, bool) {
	names := e
	inherit := e.isInherit(src)
	if inherit {
		names = e[1+len(e.source(src)):]
	}
	for len(names) > 0 {
		text, n := attrName(src, names)
		if text == name && name != "" {
			return span{names[0].Start, names[n-1].End}, true
		}
		if !inherit {
			break
		}
		names = names[n:]
	}
	return span{}, false
}

func (e entry) isInherit(src []byte) bool {
	return len(e) > 0 && e[0].Kind == syntax.TokenIdent && string(src[e[0].Start:e[0].End]) == "inherit"
}

// source returns the tokens of `(from)` in `inherit (from) a b`, or none.
func (e entry) source(src []byte) entry {
	depth := 0
	for i, t := range e[1:] {
		switch string(src[t.Start:t.End]) {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 {
			if i == 0 {
				return nil
			}
			return e[1 : i+2]
		}
	}
	return nil
}

// attrName decodes the attribute name that tokens start with and the number of
// tokens it takes. A name that is computed or has escapes gives "".
func attrName(src []byte, tokens []syntax.Token) (string, int) {
	text := func(i int) string { return string(src[tokens[i].Start:tokens[i].End]) }
	if len(tokens) == 0 {
		return "", 0
	}
	if tokens[0].Kind == syntax.TokenIdent {
		return text(0), 1
	}
	if len(tokens) > 2 && tokens[0].Kind == syntax.TokenStringOpen && text(0) == `"` &&
		tokens[1].Kind == syntax.TokenStringText && tokens[2].Kind == syntax.TokenStringClose {
		if name := text(1); !strings.ContainsAny(name, "\\\r$") {
			return name, 3
		}
	}
	return "", 1
}

// value parses the expression that e binds, or the source of an inherit. It is
// zero for `a.b = 1`, whose value is not that of a.
func (e entry) value(src []byte) syntax.Node {
	var expr entry
	if e.isInherit(src) {
		expr = e.source(src)
	} else {
		_, n := attrName(src, e)
		if len(e) > n+1 && string(src[e[n].Start:e[n].End]) == "=" {
			expr = e[n+1:]
		}
	}
	if len(expr) == 0 {
		return syntax.Node{}
	}
	tree, err := syntax.Parse(src[expr[0].Start:expr[len(expr)-1].End])
	if err != nil {
		return syntax.Node{}
	}
	return tree.Body()
}
