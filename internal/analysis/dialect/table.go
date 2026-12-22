package dialect

import (
	_ "embed"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

//go:embed table.txt
var tableText string

//go:embed determinate.txt
var determinateText string

// span is a run of releases of one implementation that treat something alike.
type span struct {
	impl Implementation
	from Version
	// to is the last one. The zero Version leaves the span open.
	to Version
	// condition is empty, "a|b" when one of these experimental features must be
	// on, "!a" when it must be off, or "~a" for a deprecated feature of Lix.
	condition string
}

type spans []span

// Builtin is one name in `builtins`.
type Builtin struct {
	Name string
	// Plain is set for a name that also works without `builtins.`. Any other is
	// a global as `__name`.
	Plain bool
	Arity int
	Args  []string
	spans spans
	doc   string
}

// manualLink is a link between pages of the manual.
var manualLink = regexp.MustCompile(`\[([^\]]+)\]\((?:\.|#|@docroot@|/)[^)]*\)`)

// Doc returns the manual's Markdown text, or "". Links inside the manual lead
// nowhere here, so only their text is kept.
func (b *Builtin) Doc() string {
	text := strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t").Replace(b.doc)
	return manualLink.ReplaceAllString(text, "$1")
}

// Global returns the name b has without `builtins.`.
func (b *Builtin) Global() string {
	if b.Plain {
		return b.Name
	}
	return "__" + b.Name
}

type tables struct {
	builtins map[string]*Builtin
	names    []string
	features map[string]spans
	syntax   map[string]spans
	// newest is the last release of each implementation in the table.
	newest map[Implementation]Version
	oldest map[Implementation]Version
	bases  [][2]Version
}

// table reads the embedded text once. The strings point into it.
var table = sync.OnceValue(loadTable)

func loadTable() *tables {
	t := &tables{
		builtins: map[string]*Builtin{}, features: map[string]spans{}, syntax: map[string]spans{},
		newest: map[Implementation]Version{}, oldest: map[Implementation]Version{},
	}
	for line := range strings.Lines(tableText) {
		cell := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch cell[0] {
		case "version":
			impl, version := implementation(cell[1]), mustVersion(cell[2])
			if _, ok := t.oldest[impl]; !ok {
				t.oldest[impl] = version
			}
			t.newest[impl] = version
		case "feature":
			t.features[cell[1]] = parseSpans(cell[2])
		case "syntax":
			t.syntax[cell[1]] = parseSpans(cell[2])
		case "builtin":
			arity, _ := strconv.Atoi(cell[4])
			t.builtins[cell[1]] = &Builtin{Name: cell[1], spans: parseSpans(cell[2]), Plain: cell[3] == "plain",
				Arity: arity, Args: strings.Fields(cell[5]), doc: cell[6]}
		}
	}
	for line := range strings.Lines(determinateText) {
		cell := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		switch cell[0] {
		case "base":
			t.bases = append(t.bases, [2]Version{mustVersion(cell[1]), mustVersion(cell[2])})
		case "builtin":
			b := t.builtins[cell[1]]
			if b == nil {
				b = &Builtin{Name: cell[1], Args: strings.Fields(cell[2]), Arity: len(strings.Fields(cell[2])), doc: cell[5]}
				t.builtins[cell[1]] = b
			}
			b.spans = append(b.spans, span{impl: Determinate, from: mustVersion(cell[3]), condition: cell[4]})
		}
	}
	for name := range t.builtins {
		t.names = append(t.names, name)
	}
	slices.Sort(t.names)
	return t
}

func implementation(name string) Implementation {
	if name == "lix" {
		return Lix
	}
	return Nix
}

func mustVersion(s string) Version {
	v, ok := parseVersion(s)
	if !ok {
		panic("dialect: bad version in table: " + s)
	}
	return v
}

// parseSpans reads "lix 2.91-;nix 2.4-2.18 flakes".
func parseSpans(s string) spans {
	var out spans
	for part := range strings.SplitSeq(s, ";") {
		cell := strings.Split(part, " ")
		from, to, _ := strings.Cut(cell[1], "-")
		sp := span{impl: implementation(cell[0]), from: mustVersion(from)}
		if to != "" {
			sp.to = mustVersion(to)
		}
		if len(cell) > 2 {
			sp.condition = cell[2]
		}
		out = append(out, sp)
	}
	return out
}

func (s spans) withCondition(feature string) spans {
	s = slices.Clone(s)
	for i := range s {
		s[i].condition = feature
	}
	return s
}

// determinateBase returns the upstream version a Determinate Nix is built on.
func (t *tables) determinateBase(v Version) Version {
	base := t.bases[0][1]
	for _, b := range t.bases {
		if !v.less(b[0]) {
			base = b[1]
		}
	}
	return base
}

// LookupBuiltin finds a name of `builtins` in any release.
func LookupBuiltin(name string) (*Builtin, bool) {
	b, ok := table().builtins[name]
	return b, ok
}

// lookupGlobal finds what a name means without `builtins.`, in any release.
func lookupGlobal(name string) (*Builtin, bool) {
	b, ok := LookupBuiltin(name)
	if ok && b.Plain {
		return b, true
	}
	if name, prefixed := strings.CutPrefix(name, "__"); prefixed {
		if b, ok := LookupBuiltin(name); ok && !b.Plain {
			return b, true
		}
	}
	return nil, false
}

// Builtins yields every builtin of any release, by name.
func Builtins() iter.Seq[*Builtin] {
	return func(yield func(*Builtin) bool) {
		t := table()
		for _, name := range t.names {
			if !yield(t.builtins[name]) {
				return
			}
		}
	}
}
