package syntax

import "strings"

// AttrName is one attribute name as written: a segment of `a."b".${c}` or a
// name in `inherit a "b";`.
type AttrName struct{ node Node }

// Range returns the source range of the name, including quotes or `${ }`.
func (a AttrName) Range() Range { return a.node.Range() }

// Static returns the name Nix gives the attribute. Every spelling of a name
// gives the same result: `a`, `"a"`, `${"a"}` and `${("a")}` are all a. It
// reports false when the name is only known at evaluation time or the source is
// too broken or unusual to be sure.
func (a AttrName) Static() (string, bool) {
	n := a.node
	if n.Kind() == "interpolation" {
		n = n.ChildByFieldName("expression")
		for n.Kind() == "parenthesized_expression" {
			n = n.ChildByFieldName("expression")
		}
		if n.Kind() == "identifier" {
			return "", false
		}
	}
	if n.IsZero() || n.HasError() || strings.Contains(n.Text(), "\r") {
		return "", false // Nix normalizes carriage returns inside strings
	}
	switch n.Kind() {
	case "identifier":
		return n.Text(), true
	case "string_expression":
		return stringValue(n)
	case "indented_string_expression":
		return indentedValue(n)
	}
	return "", false
}

// stringValue decodes a double-quoted string without interpolation.
func stringValue(n Node) (string, bool) {
	texts, _, ok := StringParts(n)
	if !ok || len(texts) > 1 {
		return "", false
	}
	return texts[0], true
}

// StringParts decodes a string into its text and the interpolations between: holes[i]
// is between texts[i] and texts[i+1]. An indented string must have none. It reports
// false for any other node and for a string that is too broken or unusual to be sure.
func StringParts(n Node) (texts []string, holes []Node, ok bool) {
	if n.HasError() || strings.Contains(n.Text(), "\r") {
		return nil, nil, false
	}
	if n.Kind() == "indented_string_expression" {
		text, ok := indentedValue(n)
		return []string{text}, nil, ok
	}
	if n.Kind() != "string_expression" {
		return nil, nil, false
	}
	var value strings.Builder
	for _, part := range n.NamedChildrenWithComments() {
		text := part.Text()
		switch part.Kind() {
		case "string_fragment":
			value.WriteString(text)
		case "escape_sequence", "dollar_escape":
			escaped, ok := strings.CutPrefix(text, `\`)
			if !ok {
				return nil, nil, false
			}
			switch escaped {
			case "n":
				escaped = "\n"
			case "r":
				escaped = "\r"
			case "t":
				escaped = "\t"
			}
			value.WriteString(escaped)
		case "interpolation":
			texts, holes = append(texts, value.String()), append(holes, part)
			value.Reset()
		default:
			return nil, nil, false
		}
	}
	return append(texts, value.String()), holes, true
}

// indentedValue decodes a one-line indented string without escapes, where
// stripping the indentation means dropping leading spaces.
func indentedValue(n Node) (string, bool) {
	parts := n.NamedChildrenWithComments()
	if len(parts) == 0 {
		return "", true
	}
	text := parts[0].Text()
	value := strings.TrimLeft(text, " ")
	if len(parts) > 1 || parts[0].Kind() != "string_fragment" || value == "" || strings.Contains(text, "\n") {
		return "", false
	}
	return value, true
}

// AttrPath is a sequence of attribute names in source order.
type AttrPath []AttrName

// AttrPathOf returns the names in an attrpath or inherited_attrs node, or a
// one-segment path for a node that is itself a name. Any other node gives nil.
// A piece the parser could not read stays in the path as a name that is not
// static, so a broken path never looks like a shorter valid one.
func AttrPathOf(n Node) AttrPath {
	switch n.Kind() {
	case "identifier", "string_expression", "interpolation":
		return AttrPath{{n}}
	case "attrpath", "inherited_attrs":
		children := n.NamedChildren()
		path := make(AttrPath, len(children))
		for i, child := range children {
			path[i] = AttrName{child}
		}
		return path
	}
	return nil
}

// Static returns every name in the path, or false when the path is empty or any
// name is not static.
func (p AttrPath) Static() ([]string, bool) {
	if len(p) == 0 {
		return nil, false
	}
	names := make([]string, len(p))
	for i, name := range p {
		var ok bool
		if names[i], ok = name.Static(); !ok {
			return nil, false
		}
	}
	return names, true
}

// IndexAt returns the index of the name at pos, or -1. A cursor resting at the
// end of a name counts as on it.
func (p AttrPath) IndexAt(pos Position) int {
	if len(p) == 0 {
		return -1
	}
	offset := p[0].node.lines.OffsetAt(pos)
	for i, name := range p {
		if name.node.StartByte() <= offset && offset <= name.node.EndByte() {
			return i
		}
	}
	return -1
}

// Entries returns the bindings and inherits written directly in an attribute
// set or in a let, in source order. Any other node has none.
func (n Node) Entries() []Node {
	switch n.Kind() {
	case "attrset_expression", "rec_attrset_expression", "let_expression", "let_attrset_expression":
	default:
		return nil
	}
	var entries []Node
	for _, child := range n.NamedChildren() {
		if child.Kind() != "binding_set" {
			continue
		}
		for _, entry := range child.NamedChildren() {
			switch entry.Kind() {
			case "binding", "inherit", "inherit_from":
				entries = append(entries, entry)
			}
		}
	}
	return entries
}
