package eval

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxRendered is the longest text Render returns, in bytes and without the mark
// that says it was cut.
const maxRendered = 1200

// Value is a value as the library in nixlib.go describes it: cut to a fixed depth
// and width, without functions or derivations. Its text may hold a secret, so
// Render is the only way out of the package.
type Value struct{ v any }

func (v *Value) UnmarshalJSON(text []byte) error {
	d := json.NewDecoder(strings.NewReader(string(text)))
	d.UseNumber()
	return d.Decode(&v.v)
}

// Render returns the value as Nix source text. path is the option it belongs to.
// Text that may be a secret is replaced by a note.
func (v *Value) Render(path []string) string {
	hide := false
	for _, name := range path {
		hide = hide || secretName(name)
	}
	var b strings.Builder
	render(&b, v.v, last(path), hide, 0)
	return cut(b.String(), maxRendered)
}

func last(path []string) string {
	if len(path) == 0 {
		return ""
	}
	return path[len(path)-1]
}

// cut shortens s to n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

const hidden = "<hidden, may be a secret>"

func render(b *strings.Builder, v any, name string, hide bool, depth int) {
	if b.Len() > maxRendered {
		return
	}
	indent := strings.Repeat("  ", depth)
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case json.Number:
		if hide {
			b.WriteString(hidden)
		} else {
			b.WriteString(v.String())
		}
	case string:
		// A password file is named here and never read.
		location := locationName(name) && strings.HasPrefix(v, "/")
		if secretText(v) || !location && (hide || secretName(name)) {
			b.WriteString(hidden)
		} else {
			b.WriteString(syntax.QuoteString(v))
		}
	case map[string]any:
		text, _ := v["p"].(string)
		switch v["_"] {
		case "list", "merge":
			items, _ := v["v"].([]any)
			open, end := "[ ", "]"
			if v["_"] == "merge" {
				open, end = "mkMerge [ ", "]"
			}
			b.WriteString(open)
			for _, item := range items {
				render(b, item, name, hide, depth)
				b.WriteByte(' ')
			}
			writeMore(b, v["more"], "", " ")
			b.WriteString(end)
		case "attrs":
			items, _ := v["v"].([]any)
			if len(items) == 0 {
				b.WriteString("{ }")
				return
			}
			b.WriteString("{\n")
			for _, item := range items {
				pair, _ := item.([]any)
				if len(pair) != 2 {
					continue
				}
				key, _ := pair[0].(string)
				b.WriteString(indent + "  " + syntax.QuoteAttr(key) + " = ")
				render(b, pair[1], key, hide || secretName(key), depth+1)
				b.WriteString(";\n")
			}
			writeMore(b, v["more"], indent+"  ", "\n")
			b.WriteString(indent + "}")
		case "prio":
			n, _ := v["prio"].(json.Number)
			prio, _ := strconv.Atoi(n.String())
			b.WriteString(PriorityName(prio) + " ")
			render(b, v["v"], name, hide, depth)
		case "path":
			b.WriteString(text)
		case "code":
			b.WriteString(text)
		case "drv":
			b.WriteString("<derivation " + text + ">")
		case "long":
			fmt.Fprintf(b, "<string of %v bytes>", v["n"])
		case "off":
			b.WriteString("<condition is false>")
		case "cut":
			b.WriteString("...")
		default:
			fmt.Fprintf(b, "<%v>", v["_"])
		}
	}
}

func writeMore(b *strings.Builder, more any, before, after string) {
	if n, ok := more.(json.Number); ok && n != "0" {
		b.WriteString(before + "... " + n.String() + " more" + after)
	}
}

// PriorityName names the function that gives a definition this priority. Nixpkgs
// uses 100 for a definition without one.
func PriorityName(prio int) string {
	switch prio {
	case 10:
		return "mkVMOverride"
	case 50:
		return "mkForce"
	case 60:
		return "mkImageMediaOverride"
	case 1000:
		return "mkDefault"
	case 1500:
		return "mkOptionDefault"
	}
	return "mkOverride " + strconv.Itoa(prio)
}

var (
	secretWord = regexp.MustCompile(`(?i)passw(?:or)?d|passphrase|secret|token|credential|private_?key|api_?key|access_?key|encryption_?key|signing_?key|(?:^|_)psk$|htpasswd|basicauth`)
	secretLike = regexp.MustCompile(`\$(?:1|2[abxy]?|5|6|7|y|gy|argon2[a-z]*|scrypt)\$|-----BEGIN|\bgh[pousr]_\w{20}|\bgithub_pat_|\bglpat-|\bsk-\w{16}|\bxox[abprs]-|\bAKIA[0-9A-Z]{12}|AGE-SECRET-KEY|\beyJ[\w-]{10,}\.|://[^/\s:@]*:[^/\s@]+@`)
	// secretPair is a name that suggests a secret, followed by its value.
	secretPair = regexp.MustCompile(`(?i)(?:passw(?:or)?d|passphrase|secret|token|credential|(?:api|private|access)[_-]?key)\w*["']?\s*[=:]\s*\S`)
	fileName   = regexp.MustCompile(`(?:File|Files|Path|Paths|Dir|Directory|_file|_path|_dir|_FILE|_PATH)$`)
)

func locationName(name string) bool { return fileName.MatchString(name) }

// secretName reports whether an option or key with this name may hold a secret.
func secretName(name string) bool { return secretWord.MatchString(name) }

// secretText reports whether the text itself looks like a secret.
func secretText(s string) bool { return secretLike.MatchString(s) || secretPair.MatchString(s) }
