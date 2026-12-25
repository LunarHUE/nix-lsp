package scopes

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// cursor.go works out what encloses the end of a source prefix. It reads tokens
// instead of the syntax tree, because half-typed code makes the parser regroup
// text on both sides of the cursor. Only the text on the left is passed in, so
// nothing to the right of the cursor can change the answer.

type frameKind int

const (
	frameRoot frameKind = iota
	// frameSet is `{ ... }`: an attribute set or a formals list.
	frameSet
	// frameLet is a let binding list and frameBody the expression after its `in`.
	frameLet
	frameBody
	frameParen
	frameList
	frameString
	frameInterp
)

// frame is one construct that is still open.
type frame struct {
	kind frameKind
	// path is the attribute path this frame's bindings continue. pathOK is false
	// when a segment is dynamic or the path starts at a let binding.
	path   []string
	pathOK bool
	// attr is the attribute path of the current binding, up to the scan position.
	attr   []string
	attrOK bool
	// inValue is set between a binding's `=` and its `;`, and inherit from the
	// keyword to its `;`.
	inValue, inherit bool
	// direct means nothing but `(`, `rec` or a finished let list precedes the scan
	// position in this expression, so a set or string opened here is the
	// enclosing binding's own value.
	direct bool
	// pending counts `with` and `assert` heads waiting for their `;`.
	pending int
	// text is where a string's content starts, and literal is false once it holds
	// an interpolation.
	text    int
	literal bool

	// The fields below serve completion only. See completionframe.go.
	module moduleState
	// taken holds the attribute paths this set or let already defines.
	taken [][]string
	// from is set when the current inherit names a source, as in `inherit (x) a`.
	from bool
	// rec is set for `rec { ... }`, whose names are visible inside it.
	rec bool
	// names are the last two static names that lead to this frame. See settingname.go.
	names lastNames
	// callee is set for the argument of a function that takes modules.
	callee moduleHost
}

// naming reports whether an attribute name is expected.
func (f *frame) naming() bool {
	return (f.kind == frameSet || f.kind == frameLet) && !f.inValue && !f.inherit
}

func (f *frame) nextBinding() {
	f.attr, f.attrOK, f.inValue, f.inherit, f.direct = nil, true, false, false, false
}

// valuePath returns the attribute path of a value opened directly in f.
func (f *frame) valuePath() ([]string, bool) {
	switch {
	case !f.direct:
		return nil, true
	case f.kind == frameSet && f.inValue:
		return f.fullPath()
	case f.kind == frameLet && f.inValue:
		return nil, false
	case f.kind == frameParen || f.kind == frameBody:
		return f.path, f.pathOK
	}
	return nil, true
}

// fullPath returns the path of the current binding in f.
func (f *frame) fullPath() ([]string, bool) {
	return append(append([]string{}, f.path...), f.attr...), f.pathOK && f.attrOK
}

// cursor describes the end of a prefix.
type cursor struct {
	src []byte
	// tokens excludes comments.
	tokens    []syntax.Token
	inComment bool
	frame     *frame
	// stack holds every open frame, outermost first. frame is its last.
	stack []*frame
}

func (c *cursor) inString() bool { return c.frame.kind == frameString }

// after reports whether the last token is s.
func (c *cursor) after(s string) bool {
	return len(c.tokens) > 0 && c.text(len(c.tokens)-1) == s
}

func (c *cursor) text(i int) string {
	return string(c.src[c.tokens[i].Start:c.tokens[i].End])
}

// scanCursor reads prefix and describes its end.
func scanCursor(prefix []byte) cursor {
	c := cursor{src: prefix}
	stack := []*frame{{kind: frameRoot, pathOK: true, module: moduleState{ok: true}}}
	// push opens a frame at the last token.
	push := func(kind frameKind) *frame {
		path, ok := stack[len(stack)-1].valuePath()
		names := c.valueNames(stack[len(stack)-1], len(c.tokens)-2)
		if kind == frameList && !stack[len(stack)-1].module.merge {
			names = lastNames{} // a list of its own, not that of mkMerge
		}
		f := &frame{kind: kind, path: path, pathOK: ok, attrOK: true, direct: true, names: names}
		f.module = stack[len(stack)-1].openModule(kind)
		stack = append(stack, f)
		return f
	}
	// find returns the innermost frame of a kind, looking outward only through
	// parentheses, lists and lets. A bracket never closes across a brace.
	find := func(kind frameKind) int {
		for i := len(stack) - 1; i > 0; i-- {
			switch stack[i].kind {
			case kind:
				return i
			case frameSet, frameString, frameInterp:
				if kind == frameParen || kind == frameList || kind == frameLet {
					return 0
				}
			}
		}
		return 0
	}
	pop := func(kind frameKind) {
		if i := find(kind); i > 0 {
			stack = stack[:i]
			stack[i-1].direct = false
		}
	}

	for _, tok := range syntax.Lex(prefix) {
		text := string(prefix[tok.Start:tok.End])
		if tok.Kind == syntax.TokenComment {
			c.inComment = tok.End == len(prefix) &&
				(text[0] == '#' || len(text) < 4 || !strings.HasSuffix(text, "*/"))
			continue
		}
		afterDot := c.after(".")
		c.tokens = append(c.tokens, tok)
		top := stack[len(stack)-1]
		name := func(segment string, ok bool) {
			if !ok {
				segment = ""
			}
			if !afterDot {
				top.attr, top.attrOK = nil, true
			}
			top.attr = append(top.attr, segment)
			top.attrOK = top.attrOK && ok
		}

		switch tok.Kind {
		case syntax.TokenStringOpen:
			direct := top.direct
			f := push(frameString)
			if !afterDot {
				top.module.operand()
			}
			f.text, f.literal, f.direct = tok.End, text == `"`, direct

		case syntax.TokenStringText:

		case syntax.TokenStringClose:
			stack = stack[:len(stack)-1]
			literal := string(prefix[top.text:tok.Start])
			plain := top.literal && !strings.Contains(literal, `\`)
			if top = stack[len(stack)-1]; top.naming() {
				afterDot = c.beforeString() == "."
				name(literal, plain)
			} else {
				top.direct = false
				if top.inherit && plain {
					top.taken = append(top.taken, []string{literal})
				}
			}

		case syntax.TokenInterpOpen:
			if top.kind == frameString {
				top.literal = false
			} else if top.naming() {
				name("", false)
			}
			push(frameInterp)

		case syntax.TokenInterpClose:
			pop(frameInterp)

		case syntax.TokenIdent:
			if top.naming() {
				switch {
				case text == "inherit":
					top.inherit, top.from = true, false
				case text == "in" && top.kind == frameLet && !afterDot:
					top.kind, top.direct = frameBody, true
					top.module.skip = 0
				default:
					name(text, true)
				}
				continue
			}
			if top.inherit {
				top.taken = append(top.taken, []string{text})
			}
			switch text {
			case "rec":
			case "let":
				push(frameLet)
				top.module.operand()
			case "in":
				if i := find(frameLet); i > 0 {
					stack = stack[:i+1]
					stack[i].nextBinding()
					stack[i].kind, stack[i].direct, stack[i].pending = frameBody, true, 0
					stack[i].module.skip = 0
				}
			case "with", "assert":
				top.pending++
				top.direct = false
				top.module.head()
			default:
				top.direct = false
				top.module.name(text, afterDot, len(c.tokens) > 1 && c.text(len(c.tokens)-2) == "or")
			}

		case syntax.TokenPunct:
			switch text {
			case "{":
				f := push(frameSet)
				function := len(c.tokens) - 2
				if f.rec = function >= 0 && c.text(function) == "rec"; f.rec {
					function--
				}
				if function >= 0 && c.tokens[function].Kind == syntax.TokenIdent {
					f.callee = moduleHosts[c.text(function)]
					f.openArgument(c.text(function))
				}
				top.module.operand()
			case "(":
				top.from = top.from || top.inherit && c.text(len(c.tokens)-2) == "inherit"
				f := push(frameParen)
				if len(c.tokens) > 1 {
					f.openArgument(c.text(len(c.tokens) - 2))
				}
				top.module.operand()
			case "[":
				f := push(frameList)
				if len(c.tokens) > 1 {
					if m, ok := top.openModules(c.text(len(c.tokens) - 2)); ok {
						f.module = m
					}
				}
				top.module.operand()
			case "}":
				pop(frameSet)
			case ")":
				pop(frameParen)
			case "]":
				pop(frameList)
			case ";":
				for top.kind == frameBody && top.pending == 0 {
					stack = stack[:len(stack)-1]
					top = stack[len(stack)-1]
				}
				if top.pending > 0 {
					top.pending--
					top.module.headDone(top.pending)
				} else if top.kind == frameSet || top.kind == frameLet {
					top.nextBinding()
				}
			case "=":
				if top.kind != frameSet && top.kind != frameLet {
					top.direct = false
					top.module.skip = -1
					continue
				}
				if !top.naming() {
					// The previous binding lacks its ';', so its value ran into this
					// binding's name.
					top.nextBinding()
					top.pending = 0
					top.attr, top.attrOK = c.chain(len(c.tokens) - 2)
				}
				top.inValue, top.direct = true, true
				top.module.bind()
				if top.attrOK {
					top.taken = append(top.taken, top.attr)
				}
			case ",":
				if top.kind == frameSet {
					top.nextBinding()
				}
			case "?":
				if top.naming() {
					top.inValue = true // a formal's default
				}
				top.direct = false
				top.module.skip = -1
			case ".":
				if !top.naming() {
					top.direct = false
				}
			default:
				if !top.naming() {
					top.direct = false
					top.module.operator(text, top.kind)
				}
			}

		default:
			top.direct = false
			top.module.operand()
		}
	}
	c.stack, c.frame = stack, stack[len(stack)-1]
	return c
}

// beforeString returns the token before the string that the last token closes.
func (c *cursor) beforeString() string {
	for i := len(c.tokens) - 2; i > 0; i-- {
		if c.tokens[i].Kind == syntax.TokenStringOpen {
			return c.text(i - 1)
		}
	}
	return ""
}

// chain reads the dotted names that end at token i, such as `pkgs.foo."bar"`.
// It reports false when a segment is not a plain name.
func (c *cursor) chain(i int) ([]string, bool) {
	var reversed []string
	for ; i >= 0; i -= 2 {
		switch c.tokens[i].Kind {
		case syntax.TokenIdent:
			reversed = append(reversed, c.text(i))
		case syntax.TokenStringClose:
			segment := ""
			if i--; i >= 0 && c.tokens[i].Kind == syntax.TokenStringText {
				segment = c.text(i)
				i--
			}
			if i < 0 || c.text(i) != `"` || strings.Contains(segment, `\`) {
				return nil, false
			}
			reversed = append(reversed, segment)
		default:
			return nil, false
		}
		if i == 0 || c.text(i-1) != "." {
			segments := make([]string, 0, len(reversed))
			for j := len(reversed) - 1; j >= 0; j-- {
				segments = append(segments, reversed[j])
			}
			return segments, true
		}
	}
	return nil, false
}
