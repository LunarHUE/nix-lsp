package syntax

// TokenKind classifies a Token.
type TokenKind int

const (
	// TokenIdent is an identifier or keyword.
	TokenIdent TokenKind = iota
	TokenNumber
	// TokenPath is a path, search path or URI. An interpolated path is a path
	// token, an interpolation, and then further tokens.
	TokenPath
	// TokenStringOpen and TokenStringClose are the `"` or `''` delimiters, and
	// TokenStringText is the raw text between them, escapes included.
	TokenStringOpen
	TokenStringText
	TokenStringClose
	// TokenInterpOpen is `${` and TokenInterpClose the `}` that ends it.
	TokenInterpOpen
	TokenInterpClose
	TokenComment
	// TokenPunct is an operator or bracket. An unexpected byte is one too.
	TokenPunct
)

// Token is one lexical token covering src[Start:End].
type Token struct {
	Kind       TokenKind
	Start, End int
}

// operators lists the multi-byte operators, longest first.
var operators = [...]string{"...", "==", "!=", "<=", ">=", "&&", "||", "->", "//", "++", "|>", "<|"}

// Lex splits src into tokens. It accepts any input: a string or comment that is
// still open at the end simply stops there. Tokens are ordered and never
// overlap, and only whitespace lies between them.
func Lex(src []byte) []Token {
	var tokens []Token
	for lexer := NewLexer(src); ; {
		tok, ok := lexer.Next()
		if !ok {
			return tokens
		}
		tokens = append(tokens, tok)
	}
}

// Lexer gives the tokens of Lex one at a time, for sources whose token list would
// take many times their size.
type Lexer struct {
	src []byte
	i   int
	// open holds the enclosing string delimiters, interpolations and braces:
	// '"', '\'', '$' and '{'.
	open  []byte
	paths pathScanner
}

// NewLexer returns a Lexer at the start of src.
func NewLexer(src []byte) *Lexer { return &Lexer{src: src} }

func (l *Lexer) top() byte {
	if len(l.open) == 0 {
		return 0
	}
	return l.open[len(l.open)-1]
}

func (l *Lexer) pop() { l.open = l.open[:len(l.open)-1] }

// Next returns the next token, or false at the end.
func (l *Lexer) Next() (Token, bool) {
	src := l.src
	add := func(kind TokenKind, end int) (Token, bool) {
		start := l.i
		l.i = end
		return Token{kind, start, end}, true
	}
	if quote := l.top(); (quote == '"' || quote == '\'') && l.i < len(src) {
		if end := stringTextEnd(src, l.i, quote); end > l.i {
			return add(TokenStringText, end)
		}
		if src[l.i] == '$' {
			l.open = append(l.open, '$')
			return add(TokenInterpOpen, l.i+2)
		}
		l.pop()
		if quote == '\'' {
			return add(TokenStringClose, l.i+2)
		}
		return add(TokenStringClose, l.i+1)
	}

	for l.i < len(src) && (src[l.i] == ' ' || src[l.i] == '\t' || src[l.i] == '\n' || src[l.i] == '\r') {
		l.i++
	}
	if l.i == len(src) {
		return Token{}, false
	}
	i, c := l.i, src[l.i]
	switch {
	case c == '#':
		end := i
		for end < len(src) && src[end] != '\n' && src[end] != '\r' {
			end++
		}
		return add(TokenComment, end)
	case hasAt(src, i, "/*"):
		end := i + 2
		for end < len(src) && !hasAt(src, end, "*/") {
			end++
		}
		return add(TokenComment, min(end+2, len(src)))
	case c == '"':
		l.open = append(l.open, '"')
		return add(TokenStringOpen, i+1)
	case hasAt(src, i, "''"):
		l.open = append(l.open, '\'')
		return add(TokenStringOpen, i+2)
	case hasAt(src, i, "${"):
		l.open = append(l.open, '$')
		return add(TokenInterpOpen, i+2)
	case c == '}' && l.top() == '$':
		l.pop()
		return add(TokenInterpClose, i+1)
	}
	if end := l.paths.end(src, i); end > i {
		return add(TokenPath, end)
	}
	if isIdentStart(c) {
		end := i + 1
		for end < len(src) && isIdentifierByte(src[end]) {
			end++
		}
		return add(TokenIdent, end)
	}
	if isDigit(c) {
		return add(TokenNumber, numberEnd(src, i))
	}
	if c == '{' {
		l.open = append(l.open, '{')
	} else if c == '}' && l.top() == '{' {
		l.pop()
	}
	end := i + 1
	for _, op := range operators {
		if hasAt(src, i, op) {
			end = i + len(op)
			break
		}
	}
	return add(TokenPunct, end)
}

// stringTextEnd returns where the text starting at i stops: at the closing
// quote, at `${`, or at the end of src.
func stringTextEnd(src []byte, i int, quote byte) int {
	for i < len(src) {
		switch {
		case hasAt(src, i, "${"):
			return i
		case src[i] == '$' && hasAt(src, i+1, "$"):
			// `$$` is literal, and `$${` does not interpolate. Only the first '$'
			// is consumed unless a brace follows, so runs of '$' pair up.
			i += 2
			if hasAt(src, i, "{") {
				i++
			}
		case quote == '"' && src[i] == '\\':
			i += 2
		case quote == '"' && src[i] == '"':
			return i
		case quote == '\'' && hasAt(src, i, "''"):
			switch {
			case hasAt(src, i+2, "'"), hasAt(src, i+2, "$"):
				i += 3
			case hasAt(src, i+2, "\\"):
				i += 4
			default:
				return i
			}
		default:
			i++
		}
	}
	return len(src)
}

// pathScanner finds paths at increasing offsets. It remembers where the last runs
// of scheme and path characters stopped, because a scan from inside a run stops
// at the same byte. Without that, `a.b.c` would be read again at every name.
type pathScanner struct{ scheme, name int }

// end returns the end of the path, search path or URI starting at i, or i when
// there is none.
func (p *pathScanner) end(src []byte, i int) int {
	if src[i] == '<' {
		end := pathRun(src, i+1)
		if end == i+1 || src[i+1] == '/' || src[end-1] == '/' || !hasAt(src, end, ">") {
			return i
		}
		return end + 1
	}
	if isIdentStart(src[i]) && src[i] != '_' {
		end := max(i, p.scheme)
		for end < len(src) && isPathByte(src[end]) && src[end] != '_' {
			end++
		}
		p.scheme = end
		if hasAt(src, end, ":") {
			start := end + 1
			for end = start; end < len(src) && isURIByte(src[end]); end++ {
			}
			if end > start {
				return end
			}
		}
	}
	slash := i
	if src[i] == '~' {
		slash++
	} else {
		slash = max(i, p.name)
		for slash < len(src) && isPathByte(src[slash]) {
			slash++
		}
		p.name = slash
	}
	if !hasAt(src, slash, "/") || slash+1 >= len(src) {
		return i
	}
	if next := src[slash+1]; !isPathByte(next) && !hasAt(src, slash+1, "${") {
		return i
	}
	return pathRun(src, slash)
}

// pathRun skips path characters and single slashes from i.
func pathRun(src []byte, i int) int {
	for i < len(src) && (isPathByte(src[i]) || src[i] == '/' && !hasAt(src, i+1, "/") && !hasAt(src, i+1, "*")) {
		i++
	}
	return i
}

func numberEnd(src []byte, i int) int {
	digits := func(i int) int {
		for i < len(src) && isDigit(src[i]) {
			i++
		}
		return i
	}
	i = digits(i)
	if hasAt(src, i, ".") && i+1 < len(src) && isDigit(src[i+1]) {
		i = digits(i + 1)
	}
	if i < len(src) && (src[i] == 'e' || src[i] == 'E') {
		exp := i + 1
		if exp < len(src) && (src[exp] == '+' || src[exp] == '-') {
			exp++
		}
		if end := digits(exp); end > exp {
			return end
		}
	}
	return i
}

func hasAt(src []byte, i int, s string) bool {
	return i+len(s) <= len(src) && string(src[i:i+len(s)]) == s
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isAlnum(b byte) bool {
	return isDigit(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isIdentStart(b byte) bool { return b == '_' || isAlnum(b) && !isDigit(b) }

func isPathByte(b byte) bool {
	return isAlnum(b) || b == '.' || b == '_' || b == '-' || b == '+'
}

func isURIByte(b byte) bool {
	switch b {
	case '%', '/', '?', ':', '@', '&', '=', '+', '$', ',', '-', '_', '.', '!', '~', '*', '\'':
		return true
	}
	return isAlnum(b)
}
