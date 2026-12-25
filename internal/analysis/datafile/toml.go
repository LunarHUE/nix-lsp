package datafile

import (
	"regexp"
	"strconv"
	"strings"
)

// tomlParser reads TOML 1.0, as builtins.fromTOML does.
type tomlParser struct {
	text  string
	at    int
	depth int
	// complete is false once there was a date, which Nix refuses.
	complete bool
}

// tableState says how a table came to be, which decides what may add to it.
type tableState int

const (
	closed    tableState = iota // an inline table or any other value
	implicit                    // only on the way to a table: `a` in `[a.b]`
	header                      // has its own header
	dotted                      // from a dotted key
	tableList                   // the list of `[[a]]`
)

type tomlName struct {
	name       string
	start, end int
}

func (n tomlName) key(v *Value) Key {
	return Key{Name: n.name, Value: v, start: n.start, end: n.end}
}

func (p *tomlParser) parse() (*Value, error) {
	root := &Value{Kind: Set, state: header}
	table := root
	for {
		p.blank()
		switch p.next() {
		case '\n', '\r', '#':
		case 0:
			if p.at < len(p.text) {
				return nil, errSyntax
			}
			return root, nil
		case '[':
			var err error
			if table, err = p.header(root); err != nil {
				return nil, err
			}
		default:
			if err := p.pair(table); err != nil {
				return nil, err
			}
		}
		if err := p.endOfLine(); err != nil {
			return nil, err
		}
	}
}

func (p *tomlParser) next() byte {
	if p.at < len(p.text) {
		return p.text[p.at]
	}
	return 0
}

func (p *tomlParser) has(s string) bool { return strings.HasPrefix(p.text[p.at:], s) }

func (p *tomlParser) take(s string) bool {
	if !p.has(s) {
		return false
	}
	p.at += len(s)
	return true
}

func (p *tomlParser) blank() {
	for c := p.next(); c == ' ' || c == '\t'; c = p.next() {
		p.at++
	}
}

func isControl(c byte) bool { return c < ' ' && c != '\t' || c == 0x7f }

func (p *tomlParser) comment() {
	if p.next() == '#' {
		for p.at < len(p.text) && !isControl(p.text[p.at]) {
			p.at++
		}
	}
}

func (p *tomlParser) newline() bool { return p.take("\n") || p.take("\r\n") }

// endOfLine skips a comment and the end of the line.
func (p *tomlParser) endOfLine() error {
	p.blank()
	p.comment()
	if p.at < len(p.text) && !p.newline() {
		return errSyntax
	}
	return nil
}

// lines skips space, comments and newlines.
func (p *tomlParser) lines() {
	for {
		p.blank()
		p.comment()
		if !p.newline() {
			return
		}
	}
}

// header reads `[a.b]` or `[[a.b]]` and returns the table that the next lines are in.
func (p *tomlParser) header(root *Value) (*Value, error) {
	p.at++
	list := p.take("[")
	path, err := p.path()
	if err != nil {
		return nil, err
	}
	if !p.take("]") || list && !p.take("]") {
		return nil, errSyntax
	}
	table := root
	last := len(path) - 1
	for _, name := range path[:last] {
		key := table.Get(name.name)
		if key == nil {
			next := &Value{Kind: Set, state: implicit}
			table.add(name.key(next))
			table = next
			continue
		}
		switch table = key.Value; table.state {
		case closed:
			return nil, errDuplicate
		case tableList:
			table = table.Items[len(table.Items)-1]
		}
	}
	key := table.Get(path[last].name)
	if list {
		next := &Value{Kind: Set, state: header}
		switch {
		case key == nil:
			table.add(path[last].key(&Value{Kind: List, state: tableList, Items: []*Value{next}}))
		case key.Value.state == tableList:
			key.Value.Items = append(key.Value.Items, next)
		default:
			return nil, errDuplicate
		}
		return next, nil
	}
	switch {
	case key == nil:
		next := &Value{Kind: Set, state: header}
		table.add(path[last].key(next))
		return next, nil
	case key.Value.state == implicit:
		key.Value.state = header
		key.start, key.end = path[last].start, path[last].end
		return key.Value, nil
	}
	return nil, errDuplicate
}

// pair reads `a.b = value` into table.
func (p *tomlParser) pair(table *Value) error {
	path, err := p.path()
	if err != nil {
		return err
	}
	if !p.take("=") {
		return errSyntax
	}
	p.blank()
	value, err := p.value()
	if err != nil {
		return err
	}
	last := len(path) - 1
	for _, name := range path[:last] {
		key := table.Get(name.name)
		switch {
		case key == nil:
			next := &Value{Kind: Set, state: dotted}
			table.add(name.key(next))
			table = next
		case key.Value.state == dotted:
			table = key.Value
		default:
			return errDuplicate
		}
	}
	if table.Get(path[last].name) != nil {
		return errDuplicate
	}
	table.add(path[last].key(value))
	return nil
}

// path reads a dotted key and the space around it.
func (p *tomlParser) path() (path []tomlName, err error) {
	for {
		p.blank()
		name := tomlName{start: p.at}
		switch c := p.next(); c {
		case '"', '\'':
			name.start++
			if name.name, err = p.line(c); err != nil {
				return nil, err
			}
			name.end = p.at - 1
		default:
			for isBareKey(p.next()) {
				p.at++
			}
			if name.end = p.at; name.end == name.start {
				return nil, errSyntax
			}
			name.name = p.text[name.start:name.end]
		}
		if path = append(path, name); len(path) > maxDepth {
			return nil, errDepth
		}
		if p.blank(); !p.take(".") {
			return path, nil
		}
	}
}

func isBareKey(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_'
}

func (p *tomlParser) value() (*Value, error) {
	switch c := p.next(); c {
	case '"', '\'':
		if p.has(strings.Repeat(string(c), 3)) {
			return p.multiLine(c)
		}
		text, err := p.line(c)
		return &Value{Kind: String, Text: text}, err
	case '[':
		return p.nested(p.list)
	case '{':
		return p.nested(p.inline)
	}
	return p.word()
}

func (p *tomlParser) nested(read func() (*Value, error)) (*Value, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errDepth
	}
	p.at++
	v, err := read()
	p.depth--
	return v, err
}

func (p *tomlParser) list() (*Value, error) {
	v := &Value{Kind: List}
	for {
		if p.lines(); p.take("]") {
			return v, nil
		}
		item, err := p.value()
		if err != nil {
			return nil, err
		}
		v.Items = append(v.Items, item)
		if p.lines(); p.take("]") {
			return v, nil
		}
		if !p.take(",") {
			return nil, errSyntax
		}
	}
}

func (p *tomlParser) inline() (*Value, error) {
	v := &Value{Kind: Set}
	if p.blank(); p.take("}") {
		return v, nil
	}
	for {
		if err := p.pair(v); err != nil {
			return nil, err
		}
		if p.blank(); p.take("}") {
			return v, nil
		}
		if !p.take(",") {
			return nil, errSyntax
		}
	}
}

// line reads a string on one line, with or without escapes.
func (p *tomlParser) line(quote byte) (string, error) {
	p.at++
	var b strings.Builder
	for p.at < len(p.text) {
		switch c := p.text[p.at]; {
		case c == quote:
			p.at++
			return b.String(), nil
		case isControl(c):
			return "", errSyntax
		case c == '\\' && quote == '"':
			p.at++
			if !p.escape(&b) {
				return "", errSyntax
			}
		default:
			b.WriteByte(c)
			p.at++
		}
	}
	return "", errSyntax
}

func (p *tomlParser) multiLine(quote byte) (*Value, error) {
	p.at += 3
	returns := p.has("\r")
	p.newline()
	var b strings.Builder
	for p.at < len(p.text) {
		switch c := p.text[p.at]; {
		case c == quote:
			n := 1
			for p.at+n < len(p.text) && p.text[p.at+n] == quote {
				n++
			}
			if p.at += n; n < 3 {
				b.WriteString(strings.Repeat(string(quote), n))
				continue
			}
			if n > 5 {
				return nil, errSyntax
			}
			b.WriteString(strings.Repeat(string(quote), n-3))
			if returns {
				return &Value{}, nil // TOML leaves the kind of newline open
			}
			return &Value{Kind: String, Text: b.String()}, nil
		case c == '\n':
			b.WriteByte(c)
			p.at++
		case c == '\r' && p.has("\r\n"):
			returns = true
			p.at += 2
		case isControl(c):
			return nil, errSyntax
		case c == '\\' && quote == '"':
			p.at++
			before := p.at
			if p.blank(); p.newline() {
				for p.next() == ' ' || p.next() == '\t' || p.has("\n") || p.has("\r\n") {
					p.at++
				}
				continue
			}
			if p.at = before; !p.escape(&b) {
				return nil, errSyntax
			}
		default:
			b.WriteByte(c)
			p.at++
		}
	}
	return nil, errSyntax
}

var tomlEscapes = map[byte]byte{'b': '\b', 't': '\t', 'n': '\n', 'f': '\f', 'r': '\r', '"': '"', '\\': '\\'}

// escape reads what follows a backslash into b. Nix has no strings with NUL.
func (p *tomlParser) escape(b *strings.Builder) bool {
	c := p.next()
	p.at++
	digits := 4
	switch c {
	case 'U':
		digits = 8
	case 'u':
	default:
		plain, ok := tomlEscapes[c]
		b.WriteByte(plain)
		return ok
	}
	r, ok := hexRune(p.text, &p.at, digits)
	b.WriteRune(r)
	return ok && r != 0 && (r < 0xD800 || r >= 0xE000)
}

var (
	tomlDate  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}([Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})?)?|\d{2}:\d{2}:\d{2}(\.\d+)?)`)
	tomlInt   = regexp.MustCompile(`^[+-]?(0|[1-9](_?\d)*)$`)
	tomlBased = regexp.MustCompile(`^0(x[0-9a-fA-F](_?[0-9a-fA-F])*|o[0-7](_?[0-7])*|b[01](_?[01])*)$`)
	tomlFloat = regexp.MustCompile(`^[+-]?(0|[1-9](_?\d)*)(\.\d(_?\d)*)?([eE][+-]?\d(_?\d)*)?$`)
)

// word reads a value without quotes or brackets.
func (p *tomlParser) word() (*Value, error) {
	if date := tomlDate.FindString(p.text[p.at:min(len(p.text), p.at+64)]); date != "" {
		p.at += len(date)
		p.complete = false
		return &Value{}, nil
	}
	start := p.at
	for c := p.next(); isBareKey(c) || c == '+' || c == '.'; c = p.next() {
		p.at++
	}
	switch word := p.text[start:p.at]; {
	case word == "true" || word == "false":
		return &Value{Kind: Bool, Text: word}, nil
	case tomlInt.MatchString(word), tomlBased.MatchString(word):
		base := 10
		if len(word) > 1 && word[0] == '0' {
			base = 0
		}
		word = strings.ReplaceAll(word, "_", "")
		n, err := strconv.ParseInt(word, base, 64)
		if err != nil {
			return nil, errNumber
		}
		return intValue(strconv.FormatInt(n, 10)), nil
	case tomlFloat.MatchString(word):
		return floatValue(strings.ReplaceAll(word, "_", ""))
	case strings.TrimLeft(word, "+-") == "inf", strings.TrimLeft(word, "+-") == "nan":
		return &Value{}, nil
	}
	return nil, errSyntax
}
