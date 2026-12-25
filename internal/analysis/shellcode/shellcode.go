// Package shellcode finds the shell scripts in the indented strings of a Nix file, and
// places what ShellCheck says about them in the file.
package shellcode

import (
	"bytes"
	"regexp"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// kind says how a script runs, which decides what ShellCheck cannot know.
type kind int

const (
	// script is a program of its own.
	script kind = iota
	// phase is a part of a build. It runs under set -e and shares its variables with
	// the rest of the build.
	phase
	// strict is a program of its own that runs under set -e, such as a script of a
	// systemd unit or the firewall.
	strict
	// startup is read by an interactive shell, which uses the variables later.
	startup
)

// attributes are the names that hold a script wherever they are set. The grammar of
// the VS Code extension has the same list, and a test compares them.
var attributes = map[string]kind{
	"bashrcExtra":          startup,
	"buildPhase":           phase,
	"checkPhase":           phase,
	"commands":             phase,
	"configurePhase":       phase,
	"distPhase":            phase,
	"envExtra":             startup,
	"extraCommands":        strict,
	"extraStopCommands":    strict,
	"fixupPhase":           phase,
	"initExtra":            startup,
	"installCheckPhase":    phase,
	"installPhase":         phase,
	"interactiveShellInit": startup,
	"loginShellInit":       startup,
	"logoutExtra":          startup,
	"patchPhase":           phase,
	"postBuild":            phase,
	"postCheck":            phase,
	"postConfigure":        phase,
	"postDist":             phase,
	"postFixup":            phase,
	"postInstall":          phase,
	"postPatch":            phase,
	"postStart":            strict,
	"postStop":             strict,
	"preBuild":             phase,
	"preCheck":             phase,
	"preCommands":          phase,
	"preConfigure":         phase,
	"preDist":              phase,
	"preFixup":             phase,
	"preInstall":           phase,
	"prePatch":             phase,
	"preStart":             strict,
	"preStop":              strict,
	"profileExtra":         startup,
	"promptInit":           startup,
	"reload":               strict,
	"script":               strict,
	"shellHook":            startup,
	"shellInit":            startup,
	"unpackPhase":          phase,
}

// call is a function whose last argument is a script.
type call struct {
	arguments int
	kind      kind
}

// calls has the same names as the grammar, like attributes.
var calls = map[string]call{
	"runCommand":          {3, phase},
	"runCommandCC":        {3, phase},
	"runCommandLocal":     {3, phase},
	"runCommandNoCC":      {3, phase},
	"writeShellScript":    {2, script},
	"writeShellScriptBin": {2, script},
}

// application takes a set with its script in `text`.
const application = "writeShellApplication"

// otherShells are programs whose options hold scripts that are not for bash.
var otherShells = []string{"elvish", "fish", "ion", "nushell", "xonsh", "zsh"}

// Script is the script in one indented string.
type Script struct {
	// Text is what the shell gets, with a placeholder for each ${...}.
	Text string

	kind kind
	// excluded are the codes in excludeShellChecks.
	excluded []string
	tree     *syntax.Tree
	// owner is the binding or call the string belongs to.
	owner, literal syntax.Node
	pieces         []piece
}

// Find returns the scripts in tree in source order. A broken tree has none, because
// error recovery can move code to another place. A string that is a part of a longer
// expression is left out, because the rest of the script is not known.
func Find(tree *syntax.Tree) []*Script {
	if tree == nil || tree.Root().HasError() {
		return nil
	}
	var found []*Script
	tree.Walk(func(n syntax.Node) bool {
		if s := scriptIn(tree, n); s != nil {
			found = append(found, s)
		}
		return true
	})
	return found
}

// scriptIn returns the script that a binding or a call has, or nil.
func scriptIn(tree *syntax.Tree, n syntax.Node) *Script {
	s := &Script{tree: tree, owner: n}
	if b, ok := syntax.AsBinding(n); ok {
		s.literal = b.Expression()
		if s.literal.Kind() != "indented_string_expression" {
			return nil
		}
		name := lastName(b.AttrPath())
		if k, ok := attributes[name]; ok && !forOtherShell(n) {
			s.kind = k
		} else if set := n.Parent().Parent(); name == "text" && len(syntax.AttrPathOf(b.AttrPath())) == 1 && isApplication(tree, set) {
			s.kind, s.excluded = strict, excludedIn(n.Parent())
		} else {
			return nil
		}
	} else if a, ok := syntax.AsApply(n); ok && a.Argument().Kind() == "indented_string_expression" {
		name, arguments := callee(tree, a)
		c, ok := calls[name]
		if !ok || c.arguments != arguments {
			return nil
		}
		s.literal, s.kind = a.Argument(), c.kind
	} else {
		return nil
	}
	if !s.read() || otherLanguage(s.literal) {
		return nil
	}
	return s
}

// Lines returns the lines where an ignore comment covers the whole script, as a
// comment cannot stand inside the string.
func (s *Script) Lines() []int {
	return []int{s.owner.Range().Start.Line, s.literal.Range().Start.Line}
}

// lastName returns the last name in an attribute path, or "" when it is computed.
func lastName(attrpath syntax.Node) string {
	path := syntax.AttrPathOf(attrpath)
	if len(path) == 0 {
		return ""
	}
	name, _ := path[len(path)-1].Static()
	return name
}

// callee returns the name of the function that a gives its last argument to, and how
// many arguments it has then.
func callee(tree *syntax.Tree, a syntax.Apply) (name string, arguments int) {
	function := a.Function()
	for arguments = 1; ; arguments++ {
		next, ok := syntax.AsApply(function)
		if !ok {
			break
		}
		function = next.Function()
	}
	found, ok := scopes.NameAt(tree, tree.PositionAt(function.EndByte()-1))
	if !ok || found.Base.StartByte() != function.StartByte() { // the name in `a.b or name`
		return "", arguments
	}
	if len(found.Path) > 0 {
		return found.Path[len(found.Path)-1], arguments
	}
	return found.Base.Text(), arguments
}

// isApplication reports whether set is the argument of writeShellApplication.
func isApplication(tree *syntax.Tree, set syntax.Node) bool {
	a, ok := syntax.AsApply(set.Parent())
	if !ok || a.Argument().StartByte() != set.StartByte() {
		return false
	}
	name, arguments := callee(tree, a)
	return name == application && arguments == 1
}

// excludedIn returns the codes that excludeShellChecks lists in bindings.
func excludedIn(bindings syntax.Node) []string {
	var codes []string
	for _, n := range bindings.NamedChildren() {
		b, ok := syntax.AsBinding(n)
		if !ok || lastName(b.AttrPath()) != "excludeShellChecks" {
			continue
		}
		list, ok := syntax.AsList(b.Expression())
		if !ok {
			continue
		}
		for _, element := range list.Elements() {
			codes = append(codes, strings.Trim(element.Text(), `"'`))
		}
	}
	return codes
}

// forOtherShell reports whether n is a setting of a shell other than bash, such as
// programs.fish.shellInit.
func forOtherShell(n syntax.Node) bool {
	for ; !n.IsZero(); n = n.Parent() {
		b, ok := syntax.AsBinding(n)
		if !ok {
			continue
		}
		for _, name := range syntax.AttrPathOf(b.AttrPath()) {
			if name, _ := name.Static(); slices.Contains(otherShells, name) {
				return true
			}
		}
	}
	return false
}

var shell = regexp.MustCompile(`\b(ba|da|k)?sh\b|[sS]hell`)

// python matches lines of a VM test or another Python script, which some modules take
// in `script` too. None of them is valid in bash.
var python = regexp.MustCompile(`(?m)^[ \t]*((def|with|class) .*:|\w+\.\w+\([^)].*)$`)

// otherLanguage reports whether the string is Python, or starts with a #! line for
// something that is not a shell. It reads the source, where ${runtimeShell} has a name.
func otherLanguage(literal syntax.Node) bool {
	text := strings.TrimSpace(strings.TrimPrefix(literal.View(), "''"))
	line, _, _ := strings.Cut(text, "\n")
	return strings.HasPrefix(line, "#!") && !shell.MatchString(line) || mayBePython(text) && python.MatchString(text)
}

// mayBePython reports whether text has a part that python always finds. The expression is
// slow, and most scripts have none.
func mayBePython(text string) bool {
	for _, word := range []string{"def ", "with ", "class "} {
		if strings.Contains(text, word) {
			return true
		}
	}
	for i := 1; i+1 < len(text); i++ {
		if text[i] == '(' && text[i+1] != ')' {
			if c := text[i-1]; c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
				return true
			}
		}
	}
	return false
}

// placeholder stands for a ${...}. It is one plain word, since that is what most of
// them become.
const placeholder = "nix_value"

// piece says where a part of the script comes from: Text[start:end] from the bytes
// from to to of the file.
type piece struct {
	start, end, from, to int
	kind                 pieceKind
}

type pieceKind int

const (
	copied  pieceKind = iota // the same bytes
	escaped                  // an escape, which has another length in the file
	filled                   // a placeholder
)

// read fills Text and pieces the way Nix reads the string. It reports false when
// nothing but interpolations is in it.
func (s *Script) read() bool {
	src := s.tree.Content()
	tokens := s.tokens(src)
	indent := indentation(src, tokens)

	var text strings.Builder
	emit := func(from, to int, value string, k pieceKind) {
		start := text.Len()
		text.WriteString(value)
		if n := len(s.pieces); n > 0 && k == copied && s.pieces[n-1].kind == copied && s.pieces[n-1].to == from {
			s.pieces[n-1].end, s.pieces[n-1].to = text.Len(), to
			return
		}
		s.pieces = append(s.pieces, piece{start, text.Len(), from, to, k})
	}
	hasText := false
	lineStart, dropped := true, 0
	for _, t := range tokens {
		if t.kind != copied {
			emit(t.from, t.to, t.text, t.kind)
			hasText = hasText || t.kind == escaped
			lineStart = false
			continue
		}
		for i := t.from; i < t.to; i++ {
			c := src[i]
			if lineStart && c == ' ' && dropped < indent {
				dropped++
				continue
			}
			if c == '\r' && i+1 < len(src) && src[i+1] == '\n' {
				continue // ShellCheck would complain about each line
			}
			if c != ' ' {
				lineStart, dropped = c == '\n', 0
			}
			hasText = hasText || c > ' '
			emit(i, i+1, string(src[i:i+1]), copied)
		}
	}
	s.Text = text.String()
	// Nix drops the spaces before the closing quotes.
	if line := strings.LastIndexByte(s.Text, '\n') + 1; line > 0 && strings.Trim(s.Text[line:], " ") == "" {
		s.Text = s.Text[:line]
	}
	return hasText
}

type token struct {
	from, to int
	text     string // for all but copied
	kind     pieceKind
}

// tokens splits the string into plain text, escapes and interpolations.
func (s *Script) tokens(src []byte) []token {
	at, end := s.literal.StartByte()+2, s.literal.EndByte()-2
	// The first line does not count when it is blank.
	if rest := bytes.TrimLeft(src[at:end], " "); bytes.HasPrefix(rest, []byte("\n")) || bytes.HasPrefix(rest, []byte("\r\n")) {
		at = end - len(rest) + bytes.IndexByte(rest, '\n') + 1
	}
	var tokens []token
	plain := func(to int) {
		for at < to {
			i := bytes.Index(src[at:to], []byte("''"))
			if i < 0 || at+i+2 >= to {
				i = to - at
			}
			if i > 0 {
				tokens = append(tokens, token{from: at, to: at + i, kind: copied})
				at += i
				continue
			}
			length, value := 3, string(src[at+2:at+3])
			switch value {
			case "'":
				value = "''"
			case `\`:
				if at+3 >= to {
					break
				}
				length, value = 4, string(src[at+3:at+4])
				switch value {
				case "n":
					value = "\n"
				case "r":
					value = "\r"
				case "t":
					value = "\t"
				}
			}
			tokens = append(tokens, token{at, at + length, value, escaped})
			at += length
		}
	}
	for _, part := range s.literal.NamedChildrenWithComments() {
		if part.Kind() == "interpolation" {
			plain(part.StartByte())
			tokens = append(tokens, token{part.StartByte(), part.EndByte(), placeholder, filled})
			at = part.EndByte()
		}
	}
	plain(end)
	return tokens
}

// indentation returns how many spaces Nix takes from each line. Lines with only
// spaces do not count, and a tab is text.
func indentation(src []byte, tokens []token) int {
	least, spaces, lineStart := -1, 0, true
	settle := func() {
		if lineStart && (least < 0 || spaces < least) {
			least = spaces
		}
		lineStart = false
	}
	for _, t := range tokens {
		if t.kind != copied {
			settle()
			continue
		}
		for _, c := range src[t.from:t.to] {
			switch {
			case c == '\n':
				lineStart, spaces = true, 0
			case c == '\r':
			case c != ' ':
				settle()
			case lineStart:
				spaces++
			}
		}
	}
	return max(least, 0)
}

// Owner returns the binding or call that the script belongs to.
func (s *Script) Owner() syntax.Node { return s.owner }

// At returns the script around pos, or nil. It looks at nothing else in the tree unless pos
// is in an indented string.
func At(tree *syntax.Tree, pos syntax.Position) *Script {
	offset := tree.OffsetAt(pos)
	var literal syntax.Node // the innermost string
	for n := tree.Root(); !n.IsZero(); {
		if n.Kind() == "indented_string_expression" {
			literal = n
		} else if n.Kind() == "interpolation" && n.StartByte() < offset && offset < n.EndByte() {
			literal = syntax.Node{}
		}
		children := n.ChildrenTouching(offset)
		n = syntax.Node{}
		for _, child := range children {
			if child.StartByte() < offset || n.IsZero() {
				n = child
			}
		}
	}
	if literal.IsZero() || tree.Root().HasError() {
		return nil
	}
	return scriptIn(tree, literal.Parent())
}
