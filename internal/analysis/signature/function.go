package signature

import (
	"regexp"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// Function is what is known about a function without evaluating it.
type Function struct {
	Name   string
	Params []Param
	// Type is the type its documentation gives, or "".
	Type string
	// Doc is Markdown.
	Doc string
}

// Param is one argument.
type Param struct {
	// Name is empty for a set pattern without `name@`.
	Name string
	Doc  string
	// Pattern is set when the argument is a set with the attributes in Formals.
	Pattern bool
	Formals []Formal
	// Open is set when the set may have other attributes.
	Open bool
	// Fixpoint is set when a function that returns the set also works.
	Fixpoint bool
	// Filled is set when callPackage supplies the attributes that are missing.
	Filled bool
	// Partial is set when Formals are only the common ones. The label leaves the
	// optional ones out.
	Partial bool
}

// Formal is one attribute of a set pattern.
type Formal struct {
	Name string
	// Default is the source of the default, or "".
	Default string
	// Optional is set when the set may lack the attribute.
	Optional bool
	Doc      string
}

// Formal returns the attribute called name, or nil.
func (p *Param) Formal(name string) *Formal {
	i := slices.IndexFunc(p.Formals, func(f Formal) bool { return f.Name == name })
	if i < 0 {
		return nil
	}
	return &p.Formals[i]
}

// Missing returns the attributes that are not in given, required ones first.
func (p *Param) Missing(given []string) []Formal {
	seen := make(map[string]bool, len(given))
	for _, name := range given {
		seen[name] = true
	}
	var required, optional []Formal
	for _, f := range p.Formals {
		switch {
		case seen[f.Name]:
		case !f.Optional:
			required = append(required, f)
		default:
			optional = append(optional, f)
		}
	}
	return append(required, optional...)
}

// FromNode reads the function at node, or returns nil when it is something else.
func FromNode(node syntax.Node) *Function {
	f := &Function{}
	for n := node; n.Kind() == "function_expression"; n = syntax.Unwrap(n.ChildByFieldName("body")) {
		p := Param{Name: n.ChildByFieldName("universal").Text()}
		if formals := n.ChildByFieldName("formals"); !formals.IsZero() {
			p.Pattern = true
			p.Open = !formals.ChildByFieldName("ellipses").IsZero()
			p.Formals = readFormals(formals)
		}
		f.Params = append(f.Params, p)
	}
	if len(f.Params) == 0 {
		return nil
	}
	f.SetDoc(DocAbove(node))
	return f
}

// readFormals returns the attributes of a pattern with the comments beside them:
// the lines right above one, or the rest of its line.
func readFormals(node syntax.Node) []Formal {
	var formals []Formal
	var spans []Span
	base := node.StartByte()
	for _, child := range node.NamedChildren() {
		if child.Kind() != "formal" {
			continue
		}
		formals = append(formals, Formal{
			Name:     child.ChildByFieldName("name").Text(),
			Default:  child.ChildByFieldName("default").Text(),
			Optional: !child.ChildByFieldName("default").IsZero(),
		})
		spans = append(spans, Span{child.StartByte() - base, child.EndByte() - base})
	}
	text := node.Text()
	next := 0 // the first formal that ends after the comment
	above, aboveEnd := []string(nil), 0
	add := func(i int, lines ...string) {
		formals[i].Doc = strings.TrimSpace(strings.Join(append([]string{formals[i].Doc}, lines...), "\n"))
	}
	settle := func(start int) {
		if len(above) > 0 && strings.Count(text[aboveEnd:start], "\n") <= 1 {
			add(next, above...)
		}
		above = nil
	}
	for _, tok := range syntax.Lex([]byte(text)) {
		for next < len(spans) && spans[next].End <= tok.Start {
			settle(spans[next].Start)
			next++
		}
		if tok.Kind != syntax.TokenComment || next < len(spans) && spans[next].Start < tok.Start {
			continue
		}
		comment := syntax.CommentText(text[tok.Start:tok.End])
		sameLine := next > 0 && !strings.Contains(text[spans[next-1].End:tok.Start], "\n")
		lastOnLine := next == len(spans) || strings.Contains(text[tok.End:spans[next].Start], "\n")
		if sameLine && lastOnLine {
			add(next-1, comment)
			continue
		}
		if next == len(spans) {
			continue
		}
		if len(above) > 0 && strings.Count(text[aboveEnd:tok.Start], "\n") > 1 {
			above = nil
		}
		above, aboveEnd = append(above, comment), tok.End
	}
	return formals
}

// DocAbove returns the comment that documents the function at node. It stands
// right before the function or right above the binding that holds it.
func DocAbove(node syntax.Node) string {
	for {
		parent := node.Parent()
		if parent.IsZero() {
			return ""
		}
		if text := commentsBefore(parent, node); text != "" {
			return text
		}
		switch parent.Kind() {
		case "parenthesized_expression", "binding":
			node = parent
		case "binding_set":
			// Comments above the first binding are outside the set.
			if node.StartByte() != parent.StartByte() {
				return ""
			}
			node = parent
		default:
			return ""
		}
	}
}

func commentsBefore(parent, node syntax.Node) string {
	source := parent.Text()
	var lines []string
	sibling := ""
	end := 0
	for _, child := range parent.NamedChildrenWithComments() {
		comment := child.Kind() == "comment"
		if child.StartByte() == node.StartByte() && !comment {
			if len(lines) > 0 && strings.Count(source[end:child.StartByte()-parent.StartByte()], "\n") <= 1 {
				return strings.Join(lines, "\n")
			}
			return ""
		}
		if !comment {
			lines, sibling = nil, child.Kind()
			end = child.EndByte() - parent.StartByte()
			continue
		}
		start := child.StartByte() - parent.StartByte()
		between := source[end:start]
		end = child.EndByte() - parent.StartByte()
		if parent.Kind() == "binding_set" && sibling != "" && len(lines) == 0 && !strings.Contains(between, "\n") {
			continue // it ends the line of the previous binding
		}
		if strings.Count(between, "\n") > 1 {
			lines = nil
		}
		lines = append(lines, syntax.CommentText(child.Text()))
	}
	return ""
}

// numbered matches the text that nixpkgs puts where nobody described an argument.
var numbered = regexp.MustCompile(`^\d+\\?\. Function argument$`)

// SetDoc sets the documentation of f and of its arguments from a doc comment in
// the form nixpkgs uses, with `# Type` and `# Inputs` sections.
func (f *Function) SetDoc(doc string) {
	f.Doc = doc
	if !strings.Contains(doc, "# ") {
		return
	}
	f.Type = strings.TrimSpace(strings.Trim(section(doc, "Type"), "`\n"))
	f.Type = strings.TrimSpace(strings.TrimPrefix(f.Type, "haskell"))
	inputs := Inputs(doc)
	for i := range f.Params {
		p := &f.Params[i]
		if doc := inputs[p.Name]; p.Doc == "" && p.Name != "" && !numbered.MatchString(doc) {
			p.Doc = doc
		}
		for j := range p.Formals {
			if p.Formals[j].Doc == "" {
				p.Formals[j].Doc = inputs[p.Formals[j].Name]
			}
		}
	}
}

// Summary returns the text of doc above its first section.
func Summary(doc string) string {
	before, _, _ := cutSection(doc, "")
	return strings.TrimSpace(before)
}

// section returns the text below the heading `# title`.
func section(doc, title string) string {
	_, text, _ := cutSection(doc, title)
	return strings.Trim(text, "\n")
}

// WithoutSection returns doc without the heading `# title` and the text below it.
func WithoutSection(doc, title string) string {
	before, _, after := cutSection(doc, title)
	return strings.TrimSpace(before + after)
}

var fence = regexp.MustCompile("^\\s*([-*]|[0-9]+\\.)?\\s*```[^`]*$")

// IsFence reports whether a line starts or ends a code block, also in a list item.
func IsFence(line string) bool {
	return strings.Contains(line, "```") && fence.MatchString(line)
}

// cutSection returns the text above the heading `# title`, the text below it and
// everything from the next heading on. An empty title stands for any heading.
func cutSection(doc, title string) (before, text, after string) {
	start, below := len(doc), len(doc)
	code, at := false, 0
	for line := range strings.Lines(doc) {
		heading, isHeading := strings.CutPrefix(line, "# ")
		switch {
		case IsFence(line):
			code = !code
		case code || !isHeading: // a comment in a code block looks like a heading
		case start < len(doc):
			return doc[:start], doc[below:at], doc[at:]
		case title == "" || strings.TrimSpace(heading) == title:
			start, below = at, at+len(line)
		}
		at += len(line)
	}
	return doc[:start], doc[below:], ""
}

// Inputs reads the definition list below `# Inputs`: a line with only a name in
// backticks, then its text after a colon.
func Inputs(doc string) map[string]string {
	inputs := make(map[string]string)
	var name string
	var text []string
	flush := func() {
		joined := strings.TrimSpace(strings.Join(text, "\n"))
		body, ok := strings.CutPrefix(joined, ":")
		if ok && name != "" && inputs[name] == "" {
			inputs[name] = strings.TrimSpace(body)
		}
		name, text = "", nil
	}
	for line := range strings.SplitSeq(section(doc, "Inputs"), "\n") {
		trimmed := strings.TrimSpace(line)
		if inner, ok := inputName(trimmed); ok {
			flush()
			name = inner
			continue
		}
		text = append(text, strings.TrimPrefix(line, "  "))
	}
	flush()
	return inputs
}

func inputName(line string) (string, bool) {
	if len(line) < 3 || line[0] != '`' {
		return "", false
	}
	name, rest, ok := strings.Cut(line[1:], "`")
	return name, ok && syntax.IsPlainAttr(name) && (rest == "" || rest[0] == ' ' && strings.HasPrefix(strings.TrimSpace(rest), "("))
}

// maxDefault bounds a default in a label. Longer ones become `...`.
const maxDefault = 30

// text writes a parameter the way a function header does, starting at offset in
// UTF-16 units. It also returns where the formals are. Those that the label leaves
// out have an empty place. The formal at index keep always stays.
func (p *Param) text(offset, keep int) (string, [][2]int) {
	if !p.Pattern {
		return p.Name, nil
	}
	var b strings.Builder
	parts := make([][2]int, len(p.Formals))
	b.WriteString("{ ")
	at := offset + 2
	for i, f := range p.Formals {
		if p.Partial && f.Optional && i != keep {
			continue
		}
		label := f.Name
		if f.Default != "" {
			value := f.Default
			if len(value) > maxDefault || strings.Contains(value, "\n") {
				value = "..."
			}
			label += " ? " + value
		}
		parts[i] = [2]int{at, at + units(label)}
		b.WriteString(label + ", ")
		at = parts[i][1] + 2
	}
	text := b.String()
	switch {
	case p.Open:
		text += "... }"
	case len(p.Formals) == 0:
		text += "}"
	default:
		text = strings.TrimSuffix(text, ", ") + " }"
	}
	return text, parts
}

// units returns the length of one line in UTF-16 units.
func units(s string) int { return textpos.NewIndex([]byte(s)).PositionAt(len(s)).Character }

// Header writes f as `name arg { a, b ? 1 }`, which is not Nix but reads like a
// call.
func (f *Function) Header() string { return Help{Function: f, Formal: -1}.Label().Text }

// Label is the line an editor shows for a call.
type Label struct {
	Text string
	// Parts are the arguments to highlight, as UTF-16 offsets into Text. Active is
	// the current one. They are formals when the cursor is in one of a set.
	Parts  [][2]int
	Docs   []string
	Active int
}

// Label writes the call that h describes.
func (h Help) Label() Label {
	l := Label{Text: h.Function.Name, Active: h.Param}
	for i := range h.Function.Params {
		p := &h.Function.Params[i]
		l.Text += " "
		start := units(l.Text)
		keep := -1
		if i == h.Param {
			keep = h.Formal
		}
		text, formals := p.text(start, keep)
		l.Text += text
		if h.Formal < 0 {
			l.Parts = append(l.Parts, [2]int{start, units(l.Text)})
			l.Docs = append(l.Docs, p.Doc)
		} else if i == h.Param {
			for j, part := range formals {
				if part[1] == 0 {
					continue
				}
				if j == h.Formal {
					l.Active = len(l.Parts)
				}
				l.Parts, l.Docs = append(l.Parts, part), append(l.Docs, p.Formals[j].Doc)
			}
		}
	}
	return l
}
