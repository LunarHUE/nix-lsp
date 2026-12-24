package gosource

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// fix returns the edit that adds a missing package to the main list, written like the
// entries that are there. It returns nothing if there is no such list.
func (b *goBuild) fix(m missingPackage) []edit.Edit {
	if b.list.IsZero() || b.list.HasError() || len(b.list.NamedChildren()) == 0 {
		return nil
	}
	if at, ok := b.addCall(m); ok {
		return []edit.Edit{at}
	}
	entries := b.list.NamedChildren()
	if text := b.entry(m.dir); text != "" {
		return []edit.Edit{insertAfter(b.tree.Content(), entries[len(entries)-1], text)}
	}
	return nil
}

// localCall is an entry like `(goFiles "detach")`.
type localCall struct {
	entry, function syntax.Node
	argument        string
}

// addCall adds a call of a function that the list uses already, if one can name the
// package. The function with the longest prefix says most about where the package goes.
func (b *goBuild) addCall(m missingPackage) (edit.Edit, bool) {
	calls := map[string][]localCall{}
	best, prefix := "", ""
	for _, entry := range b.list.NamedChildren() {
		function, args := call(entry)
		if len(args) != 1 || function.Kind() != "variable_expression" {
			continue
		}
		argument, ok := b.value(args[0], nil)
		if !ok || !argument.isString {
			continue
		}
		name := function.Text()
		calls[name] = append(calls[name], localCall{entry, function, argument.text})
		dir, ok := b.reach(function, argument.text)
		if !ok {
			continue
		}
		before, ok := strings.CutSuffix(dir.rel, argument.text)
		if !ok || !strings.HasPrefix(m.dir, before) || best != "" && len(before) <= len(prefix) {
			continue
		}
		// The function may do more with its argument, or drop the Go files.
		if to, ok := b.reach(function, m.dir[len(before):]); ok && to.rel == m.dir && slices.ContainsFunc(m.files, func(file string) bool {
			return to.files.has(file) == yes
		}) {
			best, prefix = name, before
		}
	}
	if best == "" {
		return edit.Edit{}, false
	}
	same, argument := calls[best], m.dir[len(prefix):]
	text := "(" + best + " " + syntax.QuoteString(argument) + ")"
	content := b.tree.Content()
	next := len(same)
	if slices.IsSortedFunc(same, func(a, b localCall) int { return strings.Compare(a.argument, b.argument) }) {
		if i := slices.IndexFunc(same, func(c localCall) bool { return c.argument > argument }); i >= 0 {
			next = i
		}
	}
	if next == 0 {
		return insertBefore(content, same[0].entry, text), true
	}
	return insertAfter(content, same[next-1].entry, text), true
}

type reached struct {
	rel   string
	files *fileSet
}

// reach returns what a function gives for an argument, if that is one path.
func (b *goBuild) reach(function syntax.Node, argument string) (reached, bool) {
	body, env, ok := b.enterWith(function, value{isString: true, text: argument}, nil)
	if !ok {
		return reached{}, false
	}
	files, ok := b.fileset(body, env)
	if !ok || len(files.leaves(nil)) != 1 || !files.place(b, func(string) bool { return true }) {
		return reached{}, false
	}
	at := files
	for at.kind != leaf {
		at = at.parts[0]
	}
	return reached{at.rel, files}, true
}

// entry spells the path of dir like another entry does, or else from the root.
func (b *goBuild) entry(dir string) string {
	suffix := " + " + syntax.QuoteString("/"+dir) + ")"
	for _, entry := range slices.Backward(b.list.NamedChildren()) {
		entry = syntax.Unwrap(entry)
		if entry.Kind() == "path_expression" {
			if text, ok := b.literal(dir); ok {
				return text
			}
		}
		if entry.ChildByFieldName("operator").Text() != "+" {
			continue
		}
		left := entry.ChildByFieldName("left")
		if v, ok := b.value(left, nil); ok && v.name == b.root.name && (v.name != nil && v.text == "" || v.name == nil && filepath.Clean(v.text) == b.dir) {
			return "(" + left.Text() + suffix
		}
	}
	switch root := b.rootExpr; root.Kind() {
	case "path_expression":
		return "(" + root.Text() + suffix
	case "variable_expression", "identifier":
		// The list may be where the name means nothing.
		if ref := b.file.ReferenceAt(root.Range().Start); ref != nil && ref.Target != nil && ref.Target.DefScope != nil {
			scope := ref.Target.DefScope.Range
			if b.tree.OffsetAt(scope.Start) <= b.list.StartByte() && b.list.EndByte() <= b.tree.OffsetAt(scope.End) {
				return "(" + root.Text() + suffix
			}
		}
	}
	return ""
}

// literal returns the path literal for dir, from the directory of the Nix file.
func (b *goBuild) literal(dir string) (string, bool) {
	rel, err := filepath.Rel(b.evaluator.dir, b.path(dir))
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, "../") {
		rel = "./" + rel
	}
	return rel, err == nil && !strings.ContainsFunc(rel, func(r rune) bool {
		return !strings.ContainsRune("/._-+", r) && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

// line returns the blanks before n and the end of its line, if nothing but a comment
// shares the lines of n.
func line(content []byte, n syntax.Node) (indent string, start, end int, alone bool) {
	start, end = n.StartByte(), n.EndByte()
	for start > 0 && content[start-1] != '\n' {
		start--
	}
	for end < len(content) && content[end] != '\n' && content[end] != '\r' {
		end++
	}
	indent = string(content[start:n.StartByte()])
	rest := strings.TrimLeft(string(content[n.EndByte():end]), " \t")
	return indent, start, end, strings.Trim(indent, " \t") == "" && (rest == "" || rest[0] == '#')
}

func newline(content []byte) string {
	if strings.Contains(string(content), "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// insertAfter adds text behind an entry, on a line of its own if the entry has one. A
// comment behind the entry stays there.
func insertAfter(content []byte, entry syntax.Node, text string) edit.Edit {
	indent, _, end, alone := line(content, entry)
	if !alone {
		return edit.Edit{Start: entry.EndByte(), End: entry.EndByte(), Text: " " + text}
	}
	return edit.Edit{Start: end, End: end, Text: newline(content) + indent + text}
}

// insertBefore adds text in front of an entry and the comments right above it, which
// belong to the entry.
func insertBefore(content []byte, entry syntax.Node, text string) edit.Edit {
	indent, start, _, alone := line(content, entry)
	if !alone {
		return edit.Edit{Start: entry.StartByte(), End: entry.StartByte(), Text: text + " "}
	}
	for start > 0 {
		above := strings.LastIndexByte(string(content[:start-1]), '\n') + 1
		if !strings.HasPrefix(strings.TrimLeft(string(content[above:start]), " \t"), "#") {
			break
		}
		start = above
	}
	return edit.Edit{Start: start, End: start, Text: indent + text + newline(content)}
}
