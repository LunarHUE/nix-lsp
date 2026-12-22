package rename

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

// meaning writes a file with every variable replaced by the number of its
// definition, every inherit by the bindings it stands for, and without
// parentheses. Two files with the same meaning resolve every use alike.
type meaning struct {
	out   strings.Builder
	defs  map[syntax.Position]*scopes.Binding
	refs  map[syntax.Position]*scopes.Reference
	ids   map[*scopes.Variable]int
	next  int
	fresh string
	old   string
}

func meaningOf(t testing.TB, src, fresh, old string) string {
	tree, file := analyze(t, src)
	if tree.ErrorCount() > 0 {
		t.Fatalf("syntax error in %s", src)
	}
	m := &meaning{defs: map[syntax.Position]*scopes.Binding{}, refs: map[syntax.Position]*scopes.Reference{}, ids: map[*scopes.Variable]int{}, fresh: fresh, old: old}
	for _, b := range file.Bindings {
		m.defs[b.NameRange.Start] = b
	}
	for _, r := range file.References {
		m.refs[r.Range.Start] = r
	}
	m.node(tree.Body())
	return m.out.String()
}

func (m *meaning) variable(v *scopes.Variable) {
	if m.ids[v] == 0 {
		m.next++
		m.ids[v] = m.next
	}
	fmt.Fprintf(&m.out, "#%d ", m.ids[v])
}

func (m *meaning) use(n syntax.Node) {
	r := m.refs[n.Range().Start]
	if r.Target != nil && r.Target.Kind != scopes.Builtin {
		m.variable(r.Target.Var)
		return
	}
	fmt.Fprintf(&m.out, "?%s:%v ", r.Name, r.WithUncertain)
}

func (m *meaning) name(n syntax.Node) {
	name, ok := syntax.StaticName(n)
	if !ok {
		m.node(n)
		return
	}
	if name == m.fresh {
		name = m.old
	}
	fmt.Fprintf(&m.out, ".%q ", name)
	if b := m.defs[n.Range().Start]; b != nil && b.Var != nil {
		m.variable(b.Var)
	}
}

func (m *meaning) node(n syntax.Node) {
	switch n.Kind() {
	case "parenthesized_expression":
		m.node(n.ChildByFieldName("expression"))
		return
	case "variable_expression":
		m.use(n)
		return
	case "inherit", "inherit_from":
		for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
			m.out.WriteString("binding(")
			m.name(attr)
			if n.Kind() == "inherit" {
				m.use(attr)
			} else {
				m.out.WriteString("select_expression(")
				source := n.ChildByFieldName("expression")
				m.node(source)
				// The next name reads another copy of the source.
				maps.DeleteFunc(m.ids, func(v *scopes.Variable, _ int) bool {
					start, r := v.Defs[0].NameRange.Start, source.Range()
					after := start.Line > r.Start.Line || start.Line == r.Start.Line && start.Character >= r.Start.Character
					before := start.Line < r.End.Line || start.Line == r.End.Line && start.Character < r.End.Character
					return after && before
				})
				name, _ := syntax.StaticName(attr)
				if name == m.fresh {
					name = m.old
				}
				fmt.Fprintf(&m.out, ".%q )", name)
			}
			m.out.WriteString(")")
		}
		return
	case "attrpath":
		for _, attr := range n.NamedChildren() {
			m.name(attr)
		}
		return
	}
	children := n.NamedChildren()
	if len(children) == 0 {
		if b := m.defs[n.Range().Start]; b != nil && b.Var != nil {
			if b.Kind == scopes.FormalParam {
				m.name(n)
				return
			}
			m.variable(b.Var)
			return
		}
		m.out.WriteString(n.Text() + " ")
		return
	}
	if n.Kind() != "binding_set" {
		m.out.WriteString(n.Kind() + "(")
	}
	for _, child := range children {
		m.node(child)
	}
	if n.Kind() != "binding_set" {
		m.out.WriteString(")")
	}
}

// checkThereAndBack renames every variable of src to a fresh name and back. It
// returns how many renames there were, and how many refusals.
func checkThereAndBack(t testing.TB, label, src string) (done, refused int) {
	tree, file := analyze(t, src)
	for _, b := range file.Bindings {
		if b.Var == nil || b.Var.Defs[0] != b {
			continue
		}
		at := tree.OffsetAt(b.NameRange.Start)
		renamed, err := renameAt(t, src, at, "fresh")
		var refusal Refusal
		if errors.As(err, &refusal) {
			refused++
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if want, got := meaningOf(t, src, "fresh", b.Name), meaningOf(t, renamed, "fresh", b.Name); got != want {
			t.Errorf("%s: %s means something else after renaming %s\nfrom %s\nto %s\n was %s\n now %s", label, b.Name, b.Name, src, renamed, want, got)
			continue
		}
		// Every definition leads back to the original, not only the first.
		freshTree, freshFile := analyze(t, renamed)
		i := slices.IndexFunc(freshFile.Bindings, func(b *scopes.Binding) bool { return b.Name == "fresh" && b.Var != nil })
		if i < 0 {
			t.Errorf("%s: nothing is called fresh in %s", label, renamed)
			continue
		}
		back, err := renameAt(t, renamed, freshTree.OffsetAt(freshFile.Bindings[i].NameRange.Start), b.Name)
		if err != nil {
			t.Errorf("%s: %s cannot be renamed back: %v\nfrom %s\nto %s", label, b.Name, err, src, renamed)
		} else if back != src {
			t.Errorf("%s: renaming %s there and back changed\n%s\nto\n%s\nby way of\n%s", label, b.Name, src, back, renamed)
		}
		done++
	}
	return done, refused
}

func TestThereAndBackSamples(t *testing.T) {
	done := 0
	for _, sample := range syntaxtest.Samples(t) {
		n, refused := checkThereAndBack(t, sample.Name, string(sample.Src))
		t.Logf("%s: %d renamed, %d refused", sample.Name, n, refused)
		done += n
	}
	if done < 15 {
		t.Errorf("only %d renames", done)
	}
}

// generator writes valid Nix with few names, so that they shadow each other. It
// never writes `x = x;`, which an inherit cannot be told from after a rename.
type generator struct {
	*rand.Rand
	inline bool
}

func (g *generator) name() string { return string(rune('a' + g.IntN(5))) }

func (g *generator) pick(options ...string) string { return options[g.IntN(len(options))] }

func (g *generator) gap() string {
	if g.inline {
		return " "
	}
	return g.pick(" ", " ", "\n    ", "\n      ", " /* c */ ", " # c\n    ")
}

func (g *generator) set(depth int, let bool) string {
	var out strings.Builder
	free := g.Perm(5)
	take := func() string {
		name := string(rune('a' + free[0]))
		free = free[1:]
		if g.IntN(6) == 0 {
			return `"` + name + `"`
		}
		return name
	}
	inherits := 0
	for len(free) > 0 && g.IntN(5) > 0 {
		out.WriteString("\n  ")
		switch g.IntN(4) {
		case 0:
			// Two inherits with nothing between them could be one that was split.
			if inherits++; inherits > 1 {
				continue
			}
			out.WriteString("inherit" + g.pick("", g.gap()+"("+g.expr(depth-1)+")"))
			for n := 1 + g.IntN(3); n > 0 && len(free) > 0; n-- {
				out.WriteString(g.gap() + take())
			}
			out.WriteString(g.pick("", "", "\n    ") + ";")
		case 1:
			name := take()
			out.WriteString(name + ".a = " + g.expr(depth-1) + "; " + name + ".b = 1;")
		default:
			// The parentheses keep a value from being the same name.
			out.WriteString(take() + " = [ " + g.expr(depth-1) + " ];")
		}
	}
	return out.String()
}

func (g *generator) expr(depth int) string {
	if depth <= 0 {
		return g.pick(g.name(), g.name(), "1", `"${`+g.name()+`} a"`, "map")
	}
	e := func() string { return g.expr(depth - 1) }
	switch g.IntN(14) {
	case 0, 1, 2:
		return "(let" + g.set(depth, true) + "\nin " + e() + ")"
	case 3, 4:
		return "{" + g.set(depth, false) + "\n}"
	case 5:
		return "rec {" + g.set(depth, false) + "\n}"
	case 6:
		return "(" + g.name() + ": " + e() + ")"
	case 7:
		names := g.Perm(5)
		a, b, c := string(rune('a'+names[0])), string(rune('a'+names[1])), string(rune('a'+names[2]))
		return "({ " + a + ", " + b + " ? " + e() + g.pick("", ", ...") + " }" + g.pick("", "@"+c) + ": " + e() + ")"
	case 8:
		return "(with " + e() + "; " + e() + ")"
	case 9:
		return "[ " + e() + " " + e() + " ]"
	case 10:
		return "(" + e() + " " + e() + ")"
	case 11:
		return g.pick(g.name(), "rec {"+g.set(depth, false)+"\n}") + "." + g.name()
	case 12:
		return "''\n  x ${" + e() + "} $${a} ''${b}\n''"
	default:
		// A function that is called in sight.
		names := g.Perm(5)
		f, a, b := string(rune('a'+names[0])), string(rune('a'+names[1])), string(rune('a'+names[2]))
		return "(let " + f + " = { " + a + ", " + b + " ? 1 }: " + e() + "; in [ (" + f + " { " + a + " = [ " + e() + " ]; }) (" + f + " { inherit " + b + " " + a + "; }) ])"
	}
}

func TestThereAndBackGenerated(t *testing.T) {
	done, refused := 0, 0
	for seed := range uint64(600) {
		g := &generator{Rand: rand.New(rand.NewPCG(seed, 1)), inline: seed%2 == 0}
		src := g.expr(1 + int(seed)/200)
		if len(src) > 1500 {
			continue // hundreds of names, each renamed twice
		}
		n, r := checkThereAndBack(t, fmt.Sprint("seed ", seed), src)
		done, refused = done+n, refused+r
		if t.Failed() {
			return
		}
	}
	t.Logf("%d renamed, %d refused", done, refused)
	if done < 1500 {
		t.Errorf("only %d renames", done)
	}
}
