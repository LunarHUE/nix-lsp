// Package lspcheck finds mistakes in the JSON that the server sends to an
// editor: nulls where the protocol wants a value, ranges outside the document
// and edits that overlap. It reads the JSON and not the server's types, so it
// sees what the editor sees. Only tests import it.
package lspcheck

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// Problem is one mistake. Path names the value, such as "diagnostics[0].range".
type Problem struct {
	Path string
	Text string
}

func (p Problem) String() string { return p.Path + ": " + p.Text }

// Validate checks the result of a request about the document uri, or the params
// of a notification from the server. docs holds the text of every document by
// URI. Ranges in a document that is not in docs are only checked for order.
//
// A result that is null as a whole is valid: the protocol allows it for every
// request the server answers.
func Validate(uri string, body json.RawMessage, docs map[string][]byte) []Problem {
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return []Problem{{"", err.Error()}}
	}
	c := checker{docs: docs, indexes: map[string]*textpos.Index{}}
	c.walk("", uri, value)
	return c.problems
}

type checker struct {
	docs     map[string][]byte
	indexes  map[string]*textpos.Index
	problems []Problem
}

func (c *checker) report(path, format string, args ...any) {
	c.problems = append(c.problems, Problem{path, fmt.Sprintf(format, args...)})
}

func (c *checker) walk(path, uri string, value any) {
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			child := fmt.Sprintf("%s[%d]", path, i)
			if item == nil {
				c.report(child, "null")
			}
			c.walk(child, uri, item)
		}
		c.checkEdits(path, value)
	case map[string]any:
		c.walkObject(path, uri, value)
	}
}

func (c *checker) walkObject(path, uri string, object map[string]any) {
	// A location, and the params of publishDiagnostics, name their document.
	if own, ok := object["uri"].(string); ok {
		uri = own
	}
	if r, ok := asRange(object); ok {
		c.checkRange(path, uri, r)
		return
	}
	if _, ok := object["startLine"]; ok {
		c.checkRange(path, uri, foldingRange(object))
	}
	outer, hasOuter := asRange(object["range"])
	inner, hasInner := asRange(object["selectionRange"])
	if hasOuter && hasInner && (less(inner.Start, outer.Start) || less(outer.End, inner.End)) {
		c.report(join(path, "selectionRange"), "%v is outside range %v", inner, outer)
	}
	for _, key := range slices.Sorted(maps.Keys(object)) {
		child := join(path, key)
		switch value := object[key]; {
		case key == "data" || key == "arguments":
			// Opaque to the editor, so any value is valid.
		case value == nil:
			c.report(child, "null")
		case key == "changes":
			// The edits of a WorkspaceEdit, by document.
			changes, _ := value.(map[string]any)
			for _, target := range slices.Sorted(maps.Keys(changes)) {
				if changes[target] == nil {
					c.report(join(child, target), "null")
				}
				c.walk(join(child, target), target, changes[target])
			}
		default:
			c.walk(child, uri, value)
		}
	}
}

func (c *checker) checkRange(path, uri string, r textpos.Range) {
	if less(r.End, r.Start) {
		c.report(path, "%v ends before it starts", r)
	}
	doc, ok := c.docs[uri]
	if !ok {
		return
	}
	index := c.indexes[uri]
	if index == nil {
		index = textpos.NewIndex(doc)
		c.indexes[uri] = index
	}
	for _, position := range slices.Compact([]textpos.Position{r.Start, r.End}) {
		// The index moves a position that does not exist to one that does.
		if index.PositionAt(index.OffsetAt(position)) != position {
			c.report(path, "%v is not a position in %s", position, uri)
		}
	}
}

// checkEdits reports text edits that overlap. An editor refuses all edits of a
// document if two of them do.
func (c *checker) checkEdits(path string, items []any) {
	var ranges []textpos.Range
	for _, item := range items {
		edit, _ := item.(map[string]any)
		r, ok := asRange(edit["range"])
		if _, isEdit := edit["newText"]; !isEdit || !ok {
			return
		}
		ranges = append(ranges, r)
	}
	slices.SortStableFunc(ranges, func(a, b textpos.Range) int {
		switch {
		case less(a.Start, b.Start):
			return -1
		case less(b.Start, a.Start):
			return 1
		default:
			return 0
		}
	})
	for i := 1; i < len(ranges); i++ {
		if less(ranges[i].Start, ranges[i-1].End) {
			c.report(path, "edits at %v and %v overlap", ranges[i-1], ranges[i])
		}
	}
}

func asRange(value any) (textpos.Range, bool) {
	object, _ := value.(map[string]any)
	start, okStart := asPosition(object["start"])
	end, okEnd := asPosition(object["end"])
	return textpos.Range{Start: start, End: end}, okStart && okEnd
}

func asPosition(value any) (textpos.Position, bool) {
	object, _ := value.(map[string]any)
	line, okLine := object["line"].(float64)
	character, okCharacter := object["character"].(float64)
	return textpos.Position{Line: int(line), Character: int(character)}, okLine && okCharacter
}

// foldingRange reads a FoldingRange. It is flat, and the characters may be
// missing. They read as 0, which exists on every line.
func foldingRange(object map[string]any) textpos.Range {
	number := func(key string) int {
		n, _ := object[key].(float64)
		return int(n)
	}
	return textpos.Range{
		Start: textpos.Position{Line: number("startLine"), Character: number("startCharacter")},
		End:   textpos.Position{Line: number("endLine"), Character: number("endCharacter")},
	}
}

func less(a, b textpos.Position) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
