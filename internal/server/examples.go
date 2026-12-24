package server

import (
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// examples.go prepares the code blocks of documentation for an editor that colors them
// as Nix. Much of what the docs of nixpkgs and Nix have there is not Nix, such as
// `f 1 => 2`, and shows up as an error.

var (
	codeFence = regexp.MustCompile("^(\\s*(?:(?:[-*]|[0-9]+\\.)\\s+)?)(`{3,})\\s*([^`]*?)\\s*$")
	result    = regexp.MustCompile(`^(\s*)(=>.*)$`)
	sameLine  = regexp.MustCompile(`^(.*\S)(\s+)(=>\s.*)$`)
)

// plainFence shows text that is not in a language the editor knows. A block without a
// language gets the colors of the file that the hover is in.
func plainFence(text string) string { return fence("text", text) }

// colorable makes every Nix block of doc valid Nix, with the results of examples in
// comments, or marks it as plain text.
func colorable(doc string) string {
	if !strings.Contains(doc, "```") {
		return doc
	}
	lines := strings.Split(doc, "\n")
	for i := 0; i < len(lines); i++ {
		open := codeFence.FindStringSubmatch(lines[i])
		if open == nil {
			continue
		}
		end := i + 1
		for end < len(lines) && !closes(lines[end], open[2]) {
			end++
		}
		if language := open[3]; language == "" || language == "nix" {
			language = "text"
			if code, ok := validNix(lines[i+1 : end]); ok {
				language = "nix"
				copy(lines[i+1:end], code)
			}
			lines[i] = open[1] + open[2] + language
		}
		i = end
	}
	return strings.Join(lines, "\n")
}

func closes(line, marks string) bool {
	line = strings.TrimSpace(line)
	return strings.HasPrefix(line, marks) && strings.Trim(line, "`") == ""
}

// validNix returns code with as little of it in comments as makes it valid.
func validNix(code []string) ([]string, bool) {
	for _, try := range [][]string{code, commentResults(code, false), commentResults(code, true)} {
		tree, err := syntax.Parse([]byte(strings.Join(try, "\n")))
		if err == nil && !tree.Root().HasError() {
			return try, true
		}
	}
	return nil, false
}

// commentResults puts what follows a => in comments: up to the bracket that closes the
// result, or up to the next empty line.
func commentResults(code []string, toEmptyLine bool) []string {
	out := make([]string, len(code))
	inside, open := false, 0
	for i, line := range code {
		out[i] = line
		switch m := result.FindStringSubmatch(line); {
		case m != nil:
			out[i], inside, open = m[1]+"# "+m[2], true, 0
		case inside && strings.TrimSpace(line) != "":
			text := strings.TrimLeft(line, " \t")
			out[i] = line[:len(line)-len(text)] + "# " + text
		default:
			inside = false
			if m := sameLine.FindStringSubmatch(line); m != nil && !strings.Contains(m[1], "#") {
				out[i], inside, open = m[1]+m[2]+"# "+m[3], true, 0
				line = m[3]
			}
		}
		if inside {
			open += strings.Count(line, "[") + strings.Count(line, "{") + strings.Count(line, "(") -
				strings.Count(line, "]") - strings.Count(line, "}") - strings.Count(line, ")")
			inside = toEmptyLine || open > 0 || strings.TrimSpace(line) == "=>"
		}
	}
	return out
}
