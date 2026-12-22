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
	// open holds the enclosing string delimiters, interpolations and braces:
	// '"', '\'', '$' and '{'.
	var open []byte
	top := func() byte {
		if len(open) == 0 {
			return 0
		}
		return open[len(open)-1]
	}
	add := func(kind TokenKind, start, end int) int {
		tokens = append(tokens, Token{kind, start, end})
		return end
	}
	var paths pathScanner
	for i := 0; i < len(src); {
		if quote := top(); quote == '"' || quote == '\'' {
			end := stringTextEnd(src, i, quote)
			if end > i {
				i = add(TokenStringText, i, end)
			}
			switch {
			case i == len(src):
			case src[i] == '$':
				open = append(open, '$')
				i = add(TokenInterpOpen, i, i+2)
			default:
				open = open[:len(open)-1]
				width := 1
				if quote == '\'' {
					width = 2
				}
				i = add(TokenStringClose, i, i+width)
			}
			continue
		}

		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '#':
			end := i
			for end < len(src) && src[end] != '\n' && src[end] != '\r' {
				end++
			}
			i = add(TokenComment, i, end)
		case hasAt(src, i, "/*"):
			end := i + 2
			for end < len(src) && !hasAt(src, end, "*/") {
				end++
			}
			i = add(TokenComment, i, min(end+2, len(src)))
		case c == '"':
			open = append(open, '"')
			i = add(TokenStringOpen, i, i+1)
		case hasAt(src, i, "''"):
			open = append(open, '\'')
			i = add(TokenStringOpen, i, i+2)
		case hasAt(src, i, "${"):
			open = append(open, '$')
			i = add(TokenInterpOpen, i, i+2)
		case c == '}' && top() == '$':
			open = open[:len(open)-1]
			i = add(TokenInterpClose, i, i+1)
		default:
			if end := paths.end(src, i); end > i {
				i = add(TokenPath, i, end)
				continue
			}
			if isIdentStart(c) {
				end := i + 1
				for end < len(src) && isIdentifierByte(src[end]) {
					end++
				}
				i = add(TokenIdent, i, end)
				continue
			}
			if isDigit(c) {
				i = add(TokenNumber, i, numberEnd(src, i))
				continue
			}
			if c == '{' {
				open = append(open, '{')
			} else if c == '}' && top() == '{' {
				open = open[:len(open)-1]
			}
			end := i + 1
			for _, op := range operators {
				if hasAt(src, i, op) {
					end = i + len(op)
					break
				}
			}
			i = add(TokenPunct, i, end)
		}
	}
	return tokens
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
