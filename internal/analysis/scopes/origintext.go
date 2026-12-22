package scopes

import (
	"fmt"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// origintext.go says in words where a name comes from.

// NameSourceKind classifies a NameSource.
type NameSourceKind int

const (
	SourceArgument NameSourceKind = iota
	SourceLet
	SourceRecAttr
	SourceInherit
	SourceWith
	SourceBuiltin
)

// NameSource is a place that provides a name, or may provide it.
type NameSource struct {
	Kind NameSourceKind
	// Range is the name where it is bound, or the `with` and its environment. It
	// is zero for a builtin.
	Range syntax.Range
	// Text is Markdown, such as "let binding on line 5".
	Text string
}

const (
	// maxWiths bounds the `with` scopes one answer looks at.
	maxWiths = 8
	// maxSourceText is the longest expression a text quotes in full.
	maxSourceText = 40
)

// NameSources returns where the name used at pos comes from. Several sources are
// all `with`s, innermost first: the first one that has the name provides it. It
// returns nothing on a definition, for a file with a syntax error, and whenever
// the answer is not certain.
func (f *File) NameSources(pos syntax.Position) []NameSource {
	ref := f.lastReference(pos)
	if ref == nil || positionLess(ref.Range.End, pos) || f.body.IsZero() || f.body.Parent().HasError() {
		return nil
	}
	if ref.Target == nil {
		return f.withSources(ref)
	}
	b := ref.Target
	if b.Kind == Builtin {
		return []NameSource{{Kind: SourceBuiltin, Text: "built in"}}
	}
	source := NameSource{Range: b.NameRange}
	line := b.NameRange.Start.Line + 1
	switch b.Kind {
	case Param, FormalParam, AtPattern:
		source.Kind, source.Text = SourceArgument, "argument of this function"
		if innermostFunction(ref.Scope) != b.DefScope {
			source.Text = fmt.Sprintf("argument of the function on line %d", b.DefScope.Range.Start.Line+1)
		}
	case LetBinding:
		source.Kind, source.Text = SourceLet, fmt.Sprintf("let binding on line %d", line)
	case RecAttr:
		source.Kind, source.Text = SourceRecAttr, fmt.Sprintf("attribute of the same set on line %d", line)
	case InheritEntry:
		from := ""
		if expr := b.entry.ChildByFieldName("expression"); !expr.IsZero() {
			from = "(" + shortText(expr) + ") "
		}
		source.Kind, source.Text = SourceInherit, fmt.Sprintf("from `inherit %s%s;` on line %d", from, b.Name, line)
	default:
		return nil
	}
	return []NameSource{source}
}

func innermostFunction(s *Scope) *Scope {
	for s != nil && s.Kind != ScopeFunction {
		s = s.Parent
	}
	return s
}

// withSources returns the `with`s around ref that can provide its name. A set
// written in this file either has the name, and then hides the `with`s further
// out, or is left out.
func (f *File) withSources(ref *Reference) []NameSource {
	if _, _, ok := f.Dialect.Global(ref.Name); ok {
		return nil // a builtin of another release
	}
	var sources []NameSource
	withs := 0
	for s := ref.Scope; s != nil; s = s.Parent {
		if s.Kind != ScopeWith {
			continue
		}
		if withs++; withs > maxWiths {
			return nil
		}
		env := f.Origin(s.Env)
		_, has := f.Resolve(env, []string{ref.Name})
		has = has && env.Kind == OriginValue
		if !has && env.complete() {
			continue
		}
		sources = append(sources, NameSource{
			Kind:  SourceWith,
			Range: syntax.Range{Start: s.Range.Start, End: s.Env.Range().End},
			Text:  fmt.Sprintf("from `with %s;` on line %d", shortText(s.Env), s.Range.Start.Line+1),
		})
		if has {
			break
		}
	}
	return sources
}

// complete reports whether o is a set whose attribute names are all written in
// this file.
func (o Origin) complete() bool {
	if !isSet(o) {
		return false
	}
	for _, entry := range o.set {
		if entry.node.Kind() != "binding" {
			continue
		}
		segments := entry.node.ChildByFieldName("attrpath").NamedChildren()
		if entry.depth >= len(segments) {
			return false
		}
		if _, ok := syntax.StaticName(segments[entry.depth]); !ok {
			return false
		}
	}
	return true
}

// shortText returns the source of expr, or "…" when it is long or does not fit
// in a Markdown code span.
func shortText(expr syntax.Node) string {
	if text := expr.Text(); len(text) <= maxSourceText && !strings.ContainsAny(text, "`\r\n") {
		return text
	}
	return "…"
}

// SourcesMarkdown renders sources for a hover. link returns the URL of a range,
// or "" for none, and may be nil.
func SourcesMarkdown(sources []NameSource, link func(syntax.Range) string) string {
	texts := make([]string, len(sources))
	for i, s := range sources {
		texts[i] = s.Text
		if link == nil || s.Kind == SourceBuiltin {
			continue
		}
		if url := link(s.Range); url != "" {
			texts[i] = "[" + s.Text + "](<" + url + ">)"
		}
	}
	if len(texts) < 2 {
		return strings.Join(texts, "")
	}
	var b strings.Builder
	b.WriteString("The first of these that has it wins:\n")
	for i, text := range texts {
		fmt.Fprintf(&b, "\n%d. %s", i+1, text)
	}
	return b.String()
}
