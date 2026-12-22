package options

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Verdict is what a check knows about a value. Only Invalid may become a
// diagnostic.
type Verdict uint8

const (
	// Undecidable is the zero value, so anything unhandled stays silent.
	Undecidable Verdict = iota
	Valid
	Invalid
)

// Kind is the kind of a literal value.
type Kind uint8

const (
	_ Kind = iota
	Null
	Bool
	Int
	Float
	String
	List
	Attrs
)

// Literal is a value written out in the source.
type Literal struct {
	Kind Kind
	// Text is a string's content, or how an integer or boolean is written.
	Text string
	// Opaque means Text could not be read exactly (escapes, interpolation).
	Opaque bool
}

// Type is a parsed option type description: the members of a union. The zero
// Type accepts everything as Undecidable.
type Type struct {
	members []member
}

// member is one alternative of a union. A zero kind is a type the parser does
// not know.
type member struct {
	kind    Kind
	enum    bool   // only text is accepted
	text    string // the enum value
	pattern *regexp.Regexp
}

const (
	patternPrefix = "string matching the pattern "
	number        = `-?\d+(\.\d+)?`
	bounds        = `((,|;)? ?(meaning [<>]=?` + number + `|between ` + number + ` and ` + number + ` \(both inclusive\)))?`
)

var (
	intType    = regexp.MustCompile(`^(\d+ bit )?(signed |unsigned |positive )?integer` + bounds + `$`)
	floatType  = regexp.MustCompile(`^(positive |unsigned )?floating point number` + bounds + `$`)
	stringType = regexp.MustCompile(`^(string|non-empty string|(\(optionally newline-terminated\) )?single-line string|strings concatenated with "([^"\\]|\\.)*")$`)
	listType   = regexp.MustCompile(`^(list|non-empty \(list) of `)
	attrsType  = regexp.MustCompile(`^((lazy )?attribute set( of |$)|open submodule of )`)
	noSpaces   = regexp.MustCompile(`^[^ \t]*$`)
	// bracketEscape finds a backslash inside a bracket expression, which Nix's
	// POSIX regexes read as a plain character and Go does not.
	bracketEscape = regexp.MustCompile(`\[[^\]]*\\`)
)

// ParseType reads the prose nixpkgs generates for an option type, such as
// `null or (list of string) or value "auto" (singular enum)`.
func ParseType(desc string) Type {
	return Type{members: parseMembers(strings.TrimSpace(desc))}
}

func parseMembers(s string) []member {
	unknown := member{}
	// A regex is printed raw, so nothing after it can be split reliably. Text
	// that could be the next union member makes the whole tail unknown.
	if i := strings.Index(s, patternPrefix); i >= 0 {
		head, tail := s[:i], s[i+len(patternPrefix):]
		if head == "" {
			return []member{patternMember(tail)}
		}
		if before, ok := strings.CutSuffix(head, " or "); ok && balanced(before) {
			return append(parseMembers(before), parseMembers(s[i:])...)
		}
		if listType.MatchString(head) && !strings.Contains(tail, " or ") {
			return []member{{kind: List}}
		}
		return []member{unknown}
	}
	if parts := splitUnion(s); len(parts) > 1 {
		var out []member
		for _, part := range parts {
			out = append(out, parseMembers(strings.TrimSuffix(part, " convertible to it"))...)
		}
		return out
	}
	if inner, ok := strings.CutPrefix(s, "("); ok {
		if inner, ok := strings.CutSuffix(inner, ")"); ok && balanced(inner) {
			return parseMembers(inner)
		}
	}
	if body, ok := strings.CutPrefix(s, "one of "); ok {
		return parseEnum(body)
	}
	if body, ok := strings.CutPrefix(s, "value "); ok {
		if body, ok := strings.CutSuffix(body, " (singular enum)"); ok {
			return parseEnum(body)
		}
	}
	switch {
	case s == "null":
		return []member{{kind: Null}}
	case s == "boolean":
		return []member{{kind: Bool}}
	case intType.MatchString(s):
		return []member{{kind: Int}}
	case floatType.MatchString(s):
		return []member{{kind: Float}}
	case s == "string without spaces":
		return []member{{kind: String, pattern: noSpaces}}
	case stringType.MatchString(s):
		return []member{{kind: String}}
	case listType.MatchString(s):
		return []member{{kind: List}}
	case attrsType.MatchString(s):
		return []member{{kind: Attrs}}
	}
	return []member{unknown}
}

func patternMember(pattern string) member {
	if strings.Contains(pattern, " or ") || strings.HasSuffix(pattern, " convertible to it") || bracketEscape.MatchString(pattern) {
		return member{}
	}
	re, err := regexp.Compile(`(?s)^(?:` + pattern + `)$`)
	if err != nil {
		return member{}
	}
	return member{kind: String, pattern: re}
}

// parseEnum reads a comma-separated list of printed Nix values.
func parseEnum(s string) []member {
	var out []member
	for {
		s = strings.TrimSpace(s)
		quoted, err := strconv.QuotedPrefix(s)
		if err == nil && quoted[0] == '"' {
			text, err := strconv.Unquote(quoted)
			if err != nil {
				return []member{{}}
			}
			out = append(out, member{kind: String, enum: true, text: text})
			s = s[len(quoted):]
		} else {
			end := strings.IndexByte(s, ',')
			if end < 0 {
				end = len(s)
			}
			word := s[:end]
			switch _, err := strconv.Atoi(word); {
			case err == nil:
				out = append(out, member{kind: Int, enum: true, text: word})
			case word == "true" || word == "false":
				out = append(out, member{kind: Bool, enum: true, text: word})
			case word == "<null>" || word == "null":
				out = append(out, member{kind: Null})
			default:
				out = append(out, member{})
			}
			s = s[end:]
		}
		if s == "" {
			return out
		}
		rest, ok := strings.CutPrefix(s, ",")
		if !ok {
			return []member{{}}
		}
		s = rest
	}
}

// splitUnion splits on " or " outside quotes and parentheses.
func splitUnion(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = skipQuoted(s, i)
		case '(':
			depth++
		case ')':
			depth--
		case ' ':
			if depth == 0 && strings.HasPrefix(s[i:], " or ") {
				parts = append(parts, s[start:i])
				start = i + len(" or ")
				i = start - 1
			}
		}
	}
	return append(parts, s[start:])
}

// balanced reports whether every parenthesis in s closes within s.
func balanced(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = skipQuoted(s, i)
		case '(':
			depth++
		case ')':
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

// skipQuoted returns the index of the quote closing the one at i.
func skipQuoted(s string, i int) int {
	for i++; i < len(s) && s[i] != '"'; i++ {
		if s[i] == '\\' {
			i++
		}
	}
	return i
}

// Accepts reports whether l is a value of the type. One member that accepts it
// is enough; it is Invalid only when every member rejects it.
func (t Type) Accepts(l Literal) Verdict {
	verdict := Invalid
	for _, m := range t.members {
		switch m.accepts(l) {
		case Valid:
			return Valid
		case Undecidable:
			verdict = Undecidable
		}
	}
	if len(t.members) == 0 {
		return Undecidable
	}
	return verdict
}

func (m member) accepts(l Literal) Verdict {
	switch {
	case m.kind == 0 || l.Kind == 0:
		return Undecidable
	case m.kind == Float && l.Kind == Int:
		// Nix rejects these for some float types and accepts them for others.
		return Undecidable
	case m.kind != l.Kind:
		return Invalid
	case !m.enum && m.pattern == nil:
		return Valid
	case l.Opaque:
		return Undecidable
	case m.enum && m.text == l.Text, m.pattern != nil && m.pattern.MatchString(l.Text):
		return Valid
	}
	return Invalid
}

// Kind returns the one kind the type has besides null, or 0 when it has several or
// is not fully known.
func (t Type) Kind() Kind {
	var kind Kind
	for _, m := range t.members {
		if m.kind == 0 || kind != 0 && m.kind != kind && m.kind != Null {
			return 0
		}
		if m.kind != Null {
			kind = m.kind
		}
	}
	return kind
}

// EnumValues returns the string values the type names, in order.
func (t Type) EnumValues() []string {
	var out []string
	for _, m := range t.members {
		if m.enum && m.kind == String && !slices.Contains(out, m.text) {
			out = append(out, m.text)
		}
	}
	return out
}
