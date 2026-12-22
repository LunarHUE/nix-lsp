package optiondecl

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// text.go turns strings and default values into what a hover shows.

// stringText returns the value of a string. An interpolation that is not known stays
// as it is written.
func (e *evaluator) stringText(node syntax.Node, env *env) text {
	indented := node.Kind() == "indented_string_expression"
	parts := node.NamedChildrenWithComments()
	strip := 0
	if indented {
		strip = indentation(parts)
	}
	out := text{exact: true}
	var b strings.Builder
	lineStart := true
	for i, part := range parts {
		s := part.Text()
		switch part.Kind() {
		case "string_fragment":
			if indented {
				s = stripIndent(s, strip, lineStart, i == 0, i == len(parts)-1)
			}
		case "escape_sequence":
			s = unescape(s)
		case "dollar_escape":
			s = "" // the $ is a fragment after it
			if !indented && i+1 < len(parts) && !strings.HasPrefix(parts[i+1].Text(), "$") {
				s = "$"
			}
		case "interpolation":
			v := e.eval(part.ChildByFieldName("expression"), env)
			if inner, ok := v.(text); ok {
				s = inner.s
				out.exact = out.exact && inner.exact
			} else {
				out.exact = false
			}
		default:
			out.exact = false
		}
		lineStart = false
		b.WriteString(s)
	}
	out.s = b.String()
	return out
}

func unescape(s string) string {
	if s == "'''" {
		return "''"
	}
	s = strings.TrimPrefix(s, "''")
	switch s = strings.TrimPrefix(s, `\`); s {
	case "n":
		return "\n"
	case "r":
		return "\r"
	case "t":
		return "\t"
	}
	return s
}

// indentation returns how many spaces every line of an indented string starts with.
func indentation(parts []syntax.Node) int {
	least := -1
	spaces, counting := 0, true
	for _, part := range parts {
		if part.Kind() != "string_fragment" {
			if counting && (least < 0 || spaces < least) {
				least = spaces
			}
			counting = false
			continue
		}
		for _, c := range part.Text() {
			switch {
			case c == '\n':
				spaces, counting = 0, true
			case !counting:
			case c == ' ':
				spaces++
			default:
				if least < 0 || spaces < least {
					least = spaces
				}
				counting = false
			}
		}
	}
	return max(least, 0)
}

func stripIndent(s string, n int, lineStart, first, last bool) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if i > 0 || lineStart {
			spaces := len(line) - len(strings.TrimLeft(line, " "))
			lines[i] = line[min(n, spaces):]
		}
	}
	if first && len(lines) > 1 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	if last && len(lines) > 1 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines[len(lines)-1] = ""
	}
	return strings.Join(lines, "\n")
}

const (
	maxValueLines = 15
	maxValueBytes = 800
	maxTypeBytes  = 120
)

// source returns the Nix text of a default or example, and whether it is Markdown.
// It is "" if a reader of the declaration could not make sense of the source.
func (e *evaluator) source(t *thunk) (string, bool) {
	for range 10 {
		if t.unsure {
			return "", false
		}
		switch v := e.force(t).(type) {
		case markup:
			return shorten(strings.TrimRight(v.text.s, "\n")), v.markdown
		case constant:
			return string(v), false
		case text:
			if v.exact && !strings.Contains(v.s, "\n") {
				return shorten(syntax.QuoteString(v.s)), false
			}
		}
		if t.node.IsZero() || t.from != nil {
			return "", false
		}
		node := t.node
		for node.Kind() == "parenthesized_expression" {
			node = node.ChildByFieldName("expression")
		}
		if kind := node.Kind(); kind == "variable_expression" || kind == "identifier" {
			if next := lexical(node.Text(), t.env); next != nil && (!next.node.IsZero() || next.merged != nil) {
				t = next
				continue
			}
		}
		if t.env == nil || usesParameter(node, t.env) {
			return "", false
		}
		return shorten(dedent(node.Text())), false
	}
	return "", false
}

// usesParameter reports whether node has the name of a parameter of a function that
// the source calls, which stands for something else in every call.
func usesParameter(node syntax.Node, scope *env) bool {
	parameters := map[string]bool{}
	for s := scope; s != nil; s = s.up {
		for name := range s.names {
			if _, inner := parameters[name]; !inner {
				parameters[name] = s.called
			}
		}
	}
	found := false
	var visit func(syntax.Node)
	visit = func(n syntax.Node) {
		if n.Kind() == "variable_expression" && parameters[n.Text()] {
			found = true
		}
		for _, child := range n.NamedChildren() {
			if !found {
				visit(child)
			}
		}
	}
	visit(node)
	return found
}

// dedent removes the indentation that the lines after the first share.
func dedent(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	least := -1
	for _, line := range lines[1:] {
		if spaces := len(line) - len(strings.TrimLeft(line, " \t")); spaces < len(line) && (least < 0 || spaces < least) {
			least = spaces
		}
	}
	for i, line := range lines[1:] {
		lines[i+1] = line[min(max(least, 0), len(line)):]
	}
	return strings.Join(lines, "\n")
}

// oneLine returns the source of a type as part of a line.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxTypeBytes {
		s = strings.TrimSpace(strings.TrimSuffix(strings.ToValidUTF8(s[:maxTypeBytes], ""), "…")) + "…"
	}
	return s
}

func shorten(s string) string {
	cut := false
	if lines := strings.SplitN(s, "\n", maxValueLines+1); len(lines) > maxValueLines {
		s, cut = strings.Join(lines[:maxValueLines], "\n"), true
	}
	if len(s) > maxValueBytes {
		s, cut = strings.ToValidUTF8(s[:maxValueBytes], ""), true
	}
	if cut {
		s += "\n…"
	}
	return s
}
