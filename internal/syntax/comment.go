package syntax

import "strings"

// CommentText returns the text of one comment token without its markers and
// common indentation.
func CommentText(raw string) string {
	if strings.HasPrefix(raw, "#") {
		return strings.TrimSpace(strings.TrimLeft(raw, "#"))
	}
	raw = strings.TrimSuffix(strings.TrimPrefix(raw, "/*"), "*/")
	lines := strings.Split(strings.TrimPrefix(raw, "*"), "\n")
	indent, starred := -1, len(lines) > 1
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t\r")
		text := strings.TrimLeft(lines[i], " \t")
		if i == 0 || text == "" {
			continue
		}
		if n := len(lines[i]) - len(text); indent < 0 || n < indent {
			indent = n
		}
		starred = starred && text[0] == '*'
	}
	lines[0] = strings.TrimSpace(lines[0])
	for i := range lines {
		if i == 0 || lines[i] == "" {
			continue
		}
		lines[i] = lines[i][indent:]
		if starred {
			lines[i] = strings.TrimPrefix(strings.TrimPrefix(strings.TrimLeft(lines[i], " \t"), "*"), " ")
		}
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}
