package symbols

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// usualArguments are what every module gets.
var usualArguments = []string{"config", "lib", "options", "pkgs", "modulesPath"}

// TakesMore reports whether src is a function with an argument that is not one that every
// module gets, so that only its callers know what it stands for.
func TakesMore(src []byte) bool {
	lexer := syntax.NewLexer(src)
	next := func() string {
		for {
			token, ok := lexer.Next()
			if !ok {
				return ""
			}
			if token.Kind != syntax.TokenComment {
				return string(src[token.Start:token.End])
			}
		}
	}
	usual := func(name string) bool { return slices.Contains(usualArguments, name) }
	for text := next(); ; text = next() {
		switch text {
		case "(":
			continue
		case "{":
			before := text
			for depth := 1; depth > 0; before = text {
				switch text = next(); {
				case text == "":
					return false
				case text == "{" || text == "${" || text == "(" || text == "[":
					depth++
				case text == "}" || text == ")" || text == "]":
					depth--
				case depth == 1 && (before == "{" || before == ",") && text != "..." && text != "," && !usual(text):
					// `{ a = 1; }` is a set, and so is `{ a.b = 1; }`.
					if text = next(); text == "," || text == "?" || text == "}" {
						return true
					}
					return false
				}
			}
			if text = next(); text == "@" {
				return true
			}
		default:
			switch next() {
			case ":":
				if !usual(text) {
					return true
				}
				continue
			case "@":
				return true
			}
			return false
		}
		if text != ":" {
			return false
		}
	}
}
