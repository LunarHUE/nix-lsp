package eval

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Error is a failure in the user's configuration.
type Error struct {
	// Message is one short sentence. It never holds a definition's value.
	Message string
	// Trace is everything nix said, with values that may be secret hidden.
	Trace string
	// File is the innermost workspace file named in the error, or "".
	File string
	// Line and Column start at 1. They are 0 when nix named only the file.
	Line, Column int
	// Option is the option the message is about, if any.
	Option []string
}

func (e *Error) Error() string { return e.Message }

// files maps the names nix uses for the workspace's files to paths on disk.
type files struct {
	root  string // the directory that nix copied: the git root, or the flake
	store string // where nix copied it to, "" when unknown
}

// local returns the workspace path of a file name in nix output, or "" when the
// file belongs to an input or to nothing. Nix names a module after its directory when
// that is what was imported; local names the default.nix in it.
func (f files) local(name string) string {
	rel, ok := "", false
	if ref, rest, found := strings.Cut(strings.TrimPrefix(name, "«"), "»/"); found && strings.HasPrefix(name, "«") {
		u, err := url.Parse(strings.TrimPrefix(ref, "git+"))
		rel, ok = rest, err == nil && (u.Scheme == "file" || u.Scheme == "path") && filepath.Clean(u.Path) == f.root
	} else if rel, ok = strings.CutPrefix(name, f.store+"/"); !ok || f.store == "" {
		rel, ok = strings.CutPrefix(name, strings.TrimSuffix(f.root, "/")+"/")
	}
	if !ok || !filepath.IsLocal(rel) {
		return ""
	}
	file := filepath.Join(f.root, rel)
	inside := filepath.Join(file, "default.nix")
	if _, err := os.Stat(inside); err == nil {
		return inside
	}
	return file
}

var (
	storeSource   = regexp.MustCompile(`/nix/store/[0-9a-z]{32}-[^/\s'"]+/`)
	tracePosition = regexp.MustCompile(`^\s*at (.+):(\d+):(\d+):$`)
	errorLine     = regexp.MustCompile(`^\s*error:`)
	definedIn     = regexp.MustCompile("(?:^\\s*- In| in) [`'](.+?)'")
	aboutOption   = regexp.MustCompile("(?:options?|option definition) [`'](.+?)'(?: |$|,|\\.)")
	ownFrame      = regexp.MustCompile(`^\s*at «string»:\d+:\d+:$`)
	sourceLine    = regexp.MustCompile(`^\s*\d*\|`)
	// dottedName is an option name in the middle of a sentence.
	dottedName = regexp.MustCompile(`\b[a-z][\w-]*(?:\.(?:[A-Za-z_][\w-]*|"[^"]*"))+`)
	valueList  = regexp.MustCompile(`(?i)\s*[.:]?\s*(?:has conflicting )?definition values:?`)
)

// parseError reads what nix printed. The trace names the outermost position first,
// so the last one in the workspace is the closest to the cause.
func parseError(text string, f files) *Error {
	text = strings.Trim(plain(text), "\n")
	lines := strings.Split(text, "\n")
	e := &Error{}

	start := -1
	for i, line := range lines {
		if errorLine.MatchString(line) {
			start = i
		}
		if m := tracePosition.FindStringSubmatch(line); m != nil {
			if file := f.local(m[1]); file != "" {
				e.File = file
				e.Line, _ = strconv.Atoi(m[2])
				e.Column, _ = strconv.Atoi(m[3])
			}
		}
	}
	block := lines[max(start, 0):]
	if start < 0 {
		// Without an error line the last thing nix said is the best there is.
		block = lines[max(len(lines)-1, 0):]
	}

	var words []string
	about := ""
	for _, line := range block {
		if tracePosition.MatchString(line) {
			break
		}
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "error:"))
		if len(words) > 0 || !strings.HasPrefix(line, "-") {
			words = append(words, strings.Fields(strings.TrimPrefix(line, "- "))...)
		}
	}
	message := strings.Join(words, " ")
	if m := aboutOption.FindStringSubmatch(message); m != nil {
		about = m[1]
		e.Option = parseOptionName(about)
	}
	if about == "" && strings.HasPrefix(message, "Failed assertions") {
		for _, name := range dottedName.FindAllString(message, -1) {
			if !strings.HasSuffix(name, ".nix") {
				e.Option = parseOptionName(name)
				break
			}
		}
	}
	if at := valueList.FindStringIndex(message); at != nil {
		tail := ""
		if strings.Contains(message[at[0]:at[1]], "conflicting") {
			tail = " has conflicting definitions"
		}
		message = message[:at[0]] + tail
	}
	message = storeSource.ReplaceAllString(message, "")
	if message == "" {
		message = "the evaluation failed"
	}
	if secretLike.MatchString(message) {
		message = "the evaluation failed, and the message may hold a secret"
	}
	e.Message = cut(message, 300)

	// Module errors name the file but no line. The innermost position is then
	// somewhere in the call of nixosSystem, which says less.
	if e.Option != nil {
		for _, line := range block {
			if m := definedIn.FindStringSubmatch(line); m != nil {
				if file := f.local(m[1]); file != "" {
					e.File, e.Line, e.Column = file, 0, 0
					break
				}
			}
		}
	}
	e.Trace = hideInTrace(withoutOwnFrames(lines))
	return e
}

// withoutOwnFrames drops the frames that are in the library and not in the user's
// code: the line that says what nix was doing, the position and the source.
func withoutOwnFrames(lines []string) []string {
	var kept []string
	skipping := false
	for _, line := range lines {
		if ownFrame.MatchString(line) {
			kept, skipping = kept[:max(len(kept)-1, 0)], true
			continue
		}
		skipping = skipping && (sourceLine.MatchString(line) || strings.TrimSpace(line) == "")
		if !skipping {
			kept = append(kept, line)
		}
	}
	return kept
}

// hideInTrace joins the lines without the definition values that may be secret.
func hideInTrace(lines []string) string {
	var b strings.Builder
	secret, values := false, false
	for _, line := range lines {
		if m := aboutOption.FindStringSubmatch(line); m != nil {
			secret, values = secretName(m[1]), false
		}
		if valueList.MatchString(line) {
			values = true
			b.WriteString(line + "\n")
			continue
		}
		if values && (tracePosition.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "…")) {
			values = false
		}
		switch {
		case values && secret, values && secretName(line), secretText(line):
			if m := definedIn.FindStringIndex(line); m != nil && values {
				b.WriteString(line[:m[1]] + ": ")
			}
			b.WriteString(hidden)
		default:
			b.WriteString(line)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// parseOptionName splits a name as the module system prints it.
func parseOptionName(s string) []string {
	var path []string
	for s != "" {
		if s[0] != '"' {
			name, rest, _ := strings.Cut(s, ".")
			path, s = append(path, name), rest
			continue
		}
		end := 1
		for end < len(s) && s[end] != '"' {
			if s[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(s) {
			return append(path, s)
		}
		name, _ := unquoteNix(s[:end+1])
		path, s = append(path, name), strings.TrimPrefix(s[end+1:], ".")
	}
	return path
}

// Locate finds the binding in a file that sets the option path. The file may be a
// module below path, as home-manager's are, so a binding matches when its own path
// ends path, or when it sets a whole set that path is in. The closest match wins,
// and the first of equals. The score says how close it is, to compare files. It is
// 0 when nothing in the file sets path.
func Locate(src []byte, path []string) (at syntax.Range, score int) {
	tree, err := syntax.Parse(src)
	if err != nil {
		return syntax.Range{}, 0
	}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "binding" {
			return true
		}
		attr := n.ChildByFieldName("attrpath")
		names := syntax.AttrPathOf(attr)
		if len(names) == 0 {
			return true
		}
		full, _, ok := scopes.OptionPathAt(tree, names[len(names)-1].Range().Start)
		if s := matchPath(full, path); ok && s > score {
			score, at = s, attr.Range()
		}
		return true
	})
	return at, score
}

// matchPath scores how well a binding for have sets path, 0 for not at all.
func matchPath(have, path []string) int {
	for skip := 0; skip <= len(path)-1; skip++ {
		rest := path[skip:]
		n := min(len(have), len(rest))
		if n == 0 {
			return 0
		}
		same := 0
		for same < n && have[same] == rest[same] {
			same++
		}
		// A module below path starts at an option set, never at the last name.
		if same == len(have) && (skip == 0 || same >= 2) {
			return 2*same + b2i(skip == 0)
		}
	}
	return 0
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
