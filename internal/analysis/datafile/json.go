package datafile

import (
	"strings"
	"unicode/utf8"
)

// jsonParser reads what nlohmann's parser reads for builtins.fromJSON.
type jsonParser struct {
	text  string
	at    int
	depth int
	// complete is false once there was an integer that Nix does not have. Some versions
	// refuse it.
	complete bool
}

func (p *jsonParser) parse() (*Value, error) {
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.space(); p.at < len(p.text) {
		return nil, errSyntax
	}
	return v, nil
}

func (p *jsonParser) space() {
	for p.at < len(p.text) && strings.IndexByte(" \t\r\n", p.text[p.at]) >= 0 {
		p.at++
	}
}

// next returns the byte at the cursor, or 0 at the end.
func (p *jsonParser) next() byte {
	if p.at < len(p.text) {
		return p.text[p.at]
	}
	return 0
}

// take skips b behind any space.
func (p *jsonParser) take(b byte) bool {
	if p.space(); p.next() != b {
		return false
	}
	p.at++
	return true
}

func (p *jsonParser) value() (*Value, error) {
	p.space()
	switch c := p.next(); {
	case c == '{':
		return p.nested(p.set)
	case c == '[':
		return p.nested(p.list)
	case c == '"':
		text, _, _, err := p.str()
		return &Value{Kind: String, Text: text}, err
	case c == '-' || '0' <= c && c <= '9':
		return p.number()
	}
	for _, literal := range []string{"true", "false", "null"} {
		if strings.HasPrefix(p.text[p.at:], literal) {
			p.at += len(literal)
			kind := Bool
			if literal == "null" {
				kind = Null
			}
			return &Value{Kind: kind, Text: literal}, nil
		}
	}
	return nil, errSyntax
}

func (p *jsonParser) nested(read func() (*Value, error)) (*Value, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errDepth
	}
	p.at++
	v, err := read()
	p.depth--
	return v, err
}

func (p *jsonParser) set() (*Value, error) {
	v := &Value{Kind: Set}
	if p.take('}') {
		return v, nil
	}
	for {
		p.space()
		name, start, end, err := p.str()
		if err != nil {
			return nil, err
		}
		if v.Get(name) != nil {
			return nil, errDuplicate
		}
		if !p.take(':') {
			return nil, errSyntax
		}
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		v.add(Key{Name: name, Value: value, start: start, end: end})
		if p.take('}') {
			return v, nil
		}
		if !p.take(',') {
			return nil, errSyntax
		}
	}
}

func (p *jsonParser) list() (*Value, error) {
	v := &Value{Kind: List}
	if p.take(']') {
		return v, nil
	}
	for {
		item, err := p.value()
		if err != nil {
			return nil, err
		}
		v.Items = append(v.Items, item)
		if p.take(']') {
			return v, nil
		}
		if !p.take(',') {
			return nil, errSyntax
		}
	}
}

// str reads a string and returns where its text starts and ends.
func (p *jsonParser) str() (text string, start, end int, err error) {
	if p.next() != '"' {
		return "", 0, 0, errSyntax
	}
	p.at++
	start = p.at
	var b strings.Builder
	plain := start // where the text begins that b does not have yet
	for p.at < len(p.text) {
		switch c := p.text[p.at]; {
		case c == '"':
			end = p.at
			p.at++
			if plain == start {
				return p.text[start:end], start, end, nil
			}
			b.WriteString(p.text[plain:end])
			return b.String(), start, end, nil
		case c < ' ':
			return "", 0, 0, errSyntax
		case c != '\\':
			p.at++
		default:
			b.WriteString(p.text[plain:p.at])
			p.at++
			r, ok := p.escape()
			if !ok {
				return "", 0, 0, errSyntax
			}
			b.WriteRune(r)
			plain = p.at
		}
	}
	return "", 0, 0, errSyntax
}

var jsonEscapes = map[byte]rune{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

// escape reads what follows a backslash. Nix has no strings with NUL.
func (p *jsonParser) escape() (rune, bool) {
	c := p.next()
	p.at++
	if c != 'u' {
		r, ok := jsonEscapes[c]
		return r, ok
	}
	r, ok := hexRune(p.text, &p.at, 4)
	if !ok || r == 0 || 0xDC00 <= r && r < 0xE000 {
		return 0, false
	}
	if r < 0xD800 || r >= 0xE000 {
		return r, true
	}
	if !strings.HasPrefix(p.text[p.at:], `\u`) {
		return 0, false
	}
	p.at += 2
	low, ok := hexRune(p.text, &p.at, 4)
	if !ok || low < 0xDC00 || low >= 0xE000 {
		return 0, false
	}
	return 0x10000 + (r-0xD800)<<10 + (low - 0xDC00), true
}

// hexRune reads a character of that many hexadecimal digits at *at.
func hexRune(text string, at *int, digits int) (r rune, ok bool) {
	if *at+digits > len(text) {
		return 0, false
	}
	for _, c := range []byte(text[*at : *at+digits]) {
		d := strings.IndexByte("0123456789abcdef", c|0x20)
		if d < 0 || c < '0' {
			return 0, false
		}
		if r = r<<4 | rune(d); r > utf8.MaxRune {
			return 0, false
		}
	}
	*at += digits
	return r, true
}

func (p *jsonParser) digits() (count int) {
	for c := p.next(); '0' <= c && c <= '9'; c = p.next() {
		p.at++
		count++
	}
	return count
}

func (p *jsonParser) number() (*Value, error) {
	start := p.at
	if p.next() == '-' {
		p.at++
	}
	zero := p.next() == '0'
	if n := p.digits(); n == 0 || zero && n > 1 {
		return nil, errSyntax
	}
	float := false
	if p.next() == '.' {
		p.at++
		if float = true; p.digits() == 0 {
			return nil, errSyntax
		}
	}
	if p.next()|0x20 == 'e' {
		p.at++
		if c := p.next(); c == '+' || c == '-' {
			p.at++
		}
		if float = true; p.digits() == 0 {
			return nil, errSyntax
		}
	}
	if text := p.text[start:p.at]; float {
		return floatValue(text)
	}
	v := intValue(p.text[start:p.at])
	p.complete = p.complete && v.Kind == Int
	return v, nil
}
