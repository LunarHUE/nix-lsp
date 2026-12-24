package shellcode

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Problem is one comment in the output of `shellcheck -f json1`. Lines and columns
// count from 1, columns in characters, and the end is not a part of it.
type Problem struct {
	Line      int    `json:"line"`
	EndLine   int    `json:"endLine"`
	Column    int    `json:"column"`
	EndColumn int    `json:"endColumn"`
	Level     string `json:"level"`
	Code      int    `json:"code"`
	Message   string `json:"message"`
}

// Parse reads the output of ShellCheck.
func Parse(out string) ([]Problem, error) {
	var decoded struct {
		Comments []Problem `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		return nil, fmt.Errorf("read the output of shellcheck: %w", err)
	}
	return decoded.Comments, nil
}

var codePattern = regexp.MustCompile(`^SC[1-9][0-9]{3}$`)

// IsCode reports whether code is one of ShellCheck's.
func IsCode(code string) bool { return codePattern.MatchString(code) }

// Link returns the page that explains a code of ShellCheck.
func Link(code string) string { return "https://www.shellcheck.net/wiki/" + code }

// meaningless reports whether Nix makes the finding code wrong or useless in s.
func (s *Script) meaningless(code int) bool {
	switch code {
	case 2154: // the build or the unit sets the variable
		return true
	case 1090, 1091: // ShellCheck may not read other files, so it cannot follow source
		return true
	case 1007: // "GOFLAGS= go test", which empties a variable for one command
		return true
	case 1128, 2148: // Nix adds the #! line, so one in the text is just a comment
		return true
	case 1010: // "echo done", since a real missing semicolon is a parse error as well
		return true
	case 2164: // a failed cd ends a script that runs under set -e
		return s.kind == phase || s.kind == strict
	case 2034: // the rest of the build, the shell, or the text of a ${...} uses the variable
		return s.kind == phase || s.kind == startup || s.hasPlaceholder()
	case 2168: // a phase runs inside a function of stdenv, where local works
		return s.kind == phase
	case 2046, 2206, 2207: // paths and flags in a build have no spaces to split at
		return s.kind == phase
	case 2155: // mostly export HOME=$(mktemp -d), and the build log shows a failure
		return s.kind == phase
	}
	return false
}

// aboutConstants are the codes for a condition that never changes. It does change when
// a part of it is a ${...}.
var aboutConstants = []int{2050, 2078, 2157, 2158, 2194}

// filledLines reports whether a placeholder is on the lines of Text[start:end].
func (s *Script) filledLines(start, end int) bool {
	start = strings.LastIndexByte(s.Text[:start], '\n') + 1
	if i := strings.IndexByte(s.Text[end:], '\n'); i >= 0 {
		end += i
	} else {
		end = len(s.Text)
	}
	return slices.ContainsFunc(s.pieces, func(p piece) bool {
		return p.kind == filled && start <= p.start && p.start < end
	})
}

func (s *Script) hasPlaceholder() bool {
	return slices.ContainsFunc(s.pieces, func(p piece) bool { return p.kind == filled })
}

// Findings returns the errors and warnings among problems that count in s, with
// their places in the Nix file.
func (s *Script) Findings(problems []Problem) []diag.Finding {
	var findings []diag.Finding
	var lines []int // where each line of the script starts
	for _, p := range problems {
		severity := syntax.SeverityWarning
		switch p.Level {
		case "error":
			severity = syntax.SeverityError
		case "warning":
		default:
			continue
		}
		code := fmt.Sprintf("SC%d", p.Code)
		if s.meaningless(p.Code) || slices.Contains(s.excluded, code) {
			continue
		}
		if lines == nil {
			lines = lineStarts(s.Text)
		}
		start, ok := s.offset(lines, p.Line, p.Column)
		end, endOK := s.offset(lines, p.EndLine, p.EndColumn)
		if !ok || !endOK {
			continue
		}
		if slices.Contains(aboutConstants, p.Code) && s.filledLines(start, end) {
			continue
		}
		at, ok := s.place(start, end)
		if !ok {
			continue
		}
		findings = append(findings, diag.New(at, severity, code, p.Message))
	}
	return findings
}

func lineStarts(text string) []int {
	starts := []int{0}
	for i := range len(text) {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// offset returns the byte in Text of a position ShellCheck gave. A column after the
// end of the line is its end.
func (s *Script) offset(lines []int, line, column int) (int, bool) {
	if line < 1 || line > len(lines) || column < 1 {
		return 0, false
	}
	at := lines[line-1]
	for ; column > 1 && at < len(s.Text) && s.Text[at] != '\n'; column-- {
		_, size := utf8.DecodeRuneInString(s.Text[at:])
		at += size
	}
	return at, true
}

// place returns the range in the file of Text[start:end]. It reports false when the
// range touches a placeholder, because the finding may be about that.
func (s *Script) place(start, end int) (syntax.Range, bool) {
	if end <= start {
		// An editor shows a range without width badly, so take one character: the next
		// one, or at the end of a line the one before.
		end = start
		if start < len(s.Text) && s.Text[start] != '\n' {
			_, size := utf8.DecodeRuneInString(s.Text[start:])
			end += size
		} else {
			_, size := utf8.DecodeLastRuneInString(s.Text[:start])
			start -= size
		}
	}
	if start == end {
		return syntax.Range{}, false
	}
	from, to := -1, -1
	for _, p := range s.pieces {
		if p.kind == filled && start <= p.end && end >= p.start {
			return syntax.Range{}, false
		}
		if p.start <= start && start < p.end {
			from = p.from
			if p.kind == copied {
				from += start - p.start
			}
		}
		if p.start < end && end <= p.end {
			to = p.to
			if p.kind == copied {
				to = p.from + end - p.start
			}
		}
	}
	if from < 0 || to < from {
		return syntax.Range{}, false
	}
	return syntax.Range{Start: s.tree.PositionAt(from), End: s.tree.PositionAt(to)}, true
}
