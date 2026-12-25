package scopes

import (
	"iter"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// completionframe.go adds what completion needs to the frames scanCursor keeps:
// the option path of a set, reached only through things that keep it part of the
// module, and the names around the cursor that are already taken.

// moduleState says where a frame sits in the module the file defines. It differs
// from frame.path in two ways. It looks through `mkIf cond { }` and the like, and
// it is not ok for a set that is only an argument of some function, because the
// path from the top of the file is then unknown.
type moduleState struct {
	path []string
	ok   bool
	// skip counts the operands left before the one that is the value of the
	// current expression: 0 at its start, 1 after `mkIf`, -1 once that is past.
	skip int
	// merge is set after `mkMerge`. Every element of its list is a value, which
	// elements says inside a list.
	merge, elements bool
	// lib is set right after a leading `lib`, which may continue in `.mkIf`.
	lib bool
	// resume is set while a `with` or `assert` head at the start of the expression
	// is read. The value follows its ';'.
	resume bool
	// host is set in a module that is written in the call that makes a system.
	host moduleHost
	// value is set for a string that is the value of the option at path.
	value bool
}

// moduleHost is what the modules in the argument of a function configure.
type moduleHost int

const (
	hostNone moduleHost = iota
	hostSystem
	hostHome
	hostSubmodule
)

// moduleHosts lists the functions that take a list of modules as `modules`.
var moduleHosts = map[string]moduleHost{
	"nixosSystem": hostSystem, "darwinSystem": hostSystem, "homeManagerConfiguration": hostHome,
	"submoduleWith": hostSubmodule,
}

// ListElement stands in an option path for an element of a list. No attribute has
// this name in practice, while an attribute called "*" is common.
const ListElement = "[]"

// openArgument makes f, opened after the token before, the start of a module if it is the
// argument of `submodule`.
func (f *frame) openArgument(before string) {
	if before == "submodule" {
		f.module = moduleState{ok: true, host: hostSubmodule}
	}
}

// openModules returns the state of a list opened at the scan position in f when the
// list holds modules. before is the token in front of the list.
func (f *frame) openModules(before string) (moduleState, bool) {
	if f.kind != frameSet || !f.inValue || !f.attrOK || len(f.attr) != 1 || before != "=" && before != "++" {
		return moduleState{}, false
	}
	m := moduleState{ok: true, elements: true, host: f.callee}
	if f.callee != hostNone && f.attr[0] == "modules" {
		return m, true
	}
	m.host = f.module.host
	return m, f.module.ok && len(f.module.path) == 0 && f.attr[0] == "imports"
}

// moduleWrappers maps the functions that mark a definition without changing which
// options it sets to the number of arguments before that definition.
var moduleWrappers = map[string]int{
	"mkIf": 1, "mkMerge": 0,
	"mkDefault": 0, "mkForce": 0, "mkOverride": 1,
	"mkOptionDefault": 0, "mkVMOverride": 0, "mkImageMediaOverride": 0,
	"mkBefore": 0, "mkAfter": 0, "mkOrder": 1,
}

// openModule returns the state of a frame opened at the scan position in f.
func (f *frame) openModule(kind frameKind) moduleState {
	m := moduleState{ok: f.module.ok && f.module.skip == 0, path: f.module.path, host: f.module.host}
	switch f.kind {
	case frameSet:
		m.ok = m.ok && f.inValue && f.attrOK
		m.path = append(slices.Clip(m.path), f.attr...)
	case frameLet:
		m.ok = false
	}
	switch kind {
	case frameString:
		m.value, m.ok = m.ok, false
	case frameInterp:
		m.ok = false
	case frameList:
		if !f.module.merge {
			m.path = append(slices.Clip(m.path), ListElement)
		}
		m.elements = true
	case frameParen:
		m.merge = f.module.merge
	}
	return m
}

// valueOf returns the path of the option whose value starts at the scan position. A
// value that is already there, with after as the text from it on, is left alone.
func (f *frame) valueOf(after []byte) ([]string, bool) {
	line, _, _ := strings.Cut(string(after), "\n")
	line = strings.TrimSpace(line)
	m := f.openModule(frameParen)
	if len(m.path) > 0 && m.path[0] == "config" {
		m.path = m.path[1:]
	}
	return m.path, m.ok && len(m.path) > 0 && (line == "" || strings.IndexByte(";})#", line[0]) >= 0)
}

// operand steps over one operand of the current expression.
func (m *moduleState) operand() {
	m.lib = false
	if m.skip > 0 {
		m.skip--
	} else if !m.elements {
		m.skip = -1
	}
}

// name steps over a name. One after a dot or an `or` continues the last operand.
func (m *moduleState) name(text string, afterDot, afterOr bool) {
	candidate := !m.elements && (!afterDot && m.skip == 0 || afterDot && m.lib)
	if text == "or" || afterDot || afterOr {
		m.lib = false
	} else {
		start := m.skip == 0
		m.operand()
		m.lib = start && text == "lib"
	}
	if skip, ok := moduleWrappers[text]; ok && candidate {
		m.skip, m.merge = skip, text == "mkMerge"
	}
}

// operator steps over punctuation other than brackets and dots.
func (m *moduleState) operator(text string, kind frameKind) {
	m.lib, m.skip = false, -1
	// What came before a ':' was a function head. The module system calls only the
	// function that is the whole file, so elsewhere its body is not a module.
	if text == ":" && len(m.path) == 0 && (kind == frameRoot || kind == frameBody || kind == frameParen) {
		m.skip = 0
	}
}

func (m *moduleState) head() {
	m.resume = m.resume || m.skip == 0
	m.lib, m.skip = false, -1
}

func (m *moduleState) headDone(pending int) {
	if pending == 0 && m.resume {
		m.skip, m.resume = 0, false
	}
}

// bind starts the value of a binding.
func (m *moduleState) bind() {
	m.lib, m.resume, m.merge, m.skip = false, false, false, 0
}

// namesAfter reads the rest of the set or let that a cursor is in. src starts
// right after the word at the cursor, and inherit says that the word is in an
// inherit. It returns the attribute paths defined there, and whether the braces
// turn out to be a function's formals. A name counts once its '=' follows, so
// half-typed code between two bindings does no harm.
func namesAfter(src []byte, inherit bool) (names [][]string, formals bool) {
	c := tokensOf(src)
	return c.namesAfter(inherit)
}

func (c *cursor) namesAfter(inherit bool) (names [][]string, formals bool) {
	depth := 0
	for i, tok := range c.tokens {
		switch tok.Kind {
		case syntax.TokenStringOpen, syntax.TokenInterpOpen:
			depth++
			continue
		case syntax.TokenStringClose, syntax.TokenInterpClose:
			depth--
			continue
		case syntax.TokenIdent, syntax.TokenPunct:
		default:
			continue
		}
		switch text := c.text(i); text {
		case "{", "(", "[", "let":
			depth++
		case "}", ")", "]", "in":
			if depth--; depth < 0 {
				next := ""
				if i+1 < len(c.tokens) {
					next = c.text(i + 1)
				}
				return names, text == "}" && (next == ":" || next == "@")
			}
		case "=":
			if path, ok := c.chain(i - 1); ok && depth == 0 {
				names = append(names, path)
			}
		case ";":
			inherit = inherit && depth > 0
		case ",", "?":
			// A '?' further on is the operator that tests for an attribute.
			if depth == 0 && (text == "," || i <= 1) {
				return names, true
			}
		case "inherit":
			inherit = inherit || depth == 0
		default:
			if inherit && depth == 0 && tok.Kind == syntax.TokenIdent {
				names = append(names, []string{text})
			}
		}
	}
	return names, false
}

// namesOutside is namesAfter for the set that is some closing brackets further out.
func (c *cursor) namesOutside(brackets int) (names [][]string) {
	depth := brackets
	for i, tok := range c.tokens {
		switch tok.Kind {
		case syntax.TokenStringOpen, syntax.TokenInterpOpen:
			depth++
		case syntax.TokenStringClose, syntax.TokenInterpClose:
			depth--
		case syntax.TokenIdent, syntax.TokenPunct:
			switch c.text(i) {
			case "{", "(", "[", "let":
				depth++
			case "}", ")", "]", "in":
				depth--
			case "=":
				if path, ok := c.chain(i - 1); ok && depth == 0 {
					names = append(names, path)
				}
			}
		}
		if depth < 0 {
			break
		}
	}
	return names
}

// tokensOf returns src with its tokens except comments.
func tokensOf(src []byte) cursor {
	c := cursor{src: src}
	for _, tok := range syntax.Lex(src) {
		if tok.Kind != syntax.TokenComment {
			c.tokens = append(c.tokens, tok)
		}
	}
	return c
}

// takenBelow returns the names that the paths define directly below attr.
func takenBelow(attr []string, paths ...[][]string) map[string]bool {
	taken := map[string]bool{}
	for _, list := range paths {
		for _, path := range list {
			if n := len(attr); len(path) == n+1 && slices.Equal(path[:n], attr) {
				taken[path[n]] = true
			}
		}
	}
	return taken
}

// CompletionTrees yields the trees to judge a half-typed file by, best first: the
// file as it is and, when that has syntax errors, the file without the word at
// pos, and then only the part left of that word with every bracket closed.
func CompletionTrees(tree *syntax.Tree, pos syntax.Position) iter.Seq[*syntax.Tree] {
	content := tree.Content()
	start, end := wordAt(content, tree.OffsetAt(pos))
	return completionTrees(tree, content, start, end, "")
}

// CompletionTreesWith is CompletionTrees with name in place of the word at pos. It
// also returns the range of the word, which is empty when nothing is typed yet.
func CompletionTreesWith(tree *syntax.Tree, pos syntax.Position, name string) (word syntax.Range, trees iter.Seq[*syntax.Tree]) {
	content := tree.Content()
	start, end := wordAt(content, tree.OffsetAt(pos))
	word = syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
	return word, completionTrees(tree, content, start, end, name)
}

// completionTrees is CompletionTrees with text in place of the word.
func completionTrees(tree *syntax.Tree, content []byte, start, end int, text string) iter.Seq[*syntax.Tree] {
	return func(yield func(*syntax.Tree) bool) {
		if !yield(tree) || !tree.Root().HasError() {
			return
		}
		left := append(slices.Clip(content[:start]), text...)
		if start != end || text != "" {
			if edited, err := syntax.Parse(append(slices.Clip(left), content[end:]...)); err == nil && !yield(edited) {
				return
			}
		}
		c := scanCursor(content[:start])
		if closed, err := syntax.Parse(append(left, c.closers()...)); err == nil {
			yield(closed)
		}
	}
}

// closers returns the text that ends every open frame, for a cursor where a new
// binding can start.
func (c *cursor) closers() string {
	var b strings.Builder
	for i := len(c.stack) - 1; i > 0; i-- {
		f := c.stack[i]
		if inner := i == len(c.stack)-1; !inner {
			b.WriteString(strings.Repeat("; null", f.pending))
			if f.kind == frameSet || f.kind == frameLet {
				b.WriteString(";")
			}
		}
		switch f.kind {
		case frameSet, frameInterp:
			b.WriteString("}")
		case frameLet:
			b.WriteString(" in null")
		case frameParen:
			b.WriteString(")")
		case frameList:
			b.WriteString("]")
		case frameString:
			if c.src[f.text-1] == '"' {
				b.WriteString(`"`)
			} else {
				b.WriteString("''")
			}
		}
	}
	return b.String()
}
