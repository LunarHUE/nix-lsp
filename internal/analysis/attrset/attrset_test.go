package attrset

import (
	"fmt"
	"math/rand"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t testing.TB, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse(%q) error = %v", src, err)
	}
	return tree
}

// top returns the file's expression.
func top(t testing.TB, src string) syntax.Node {
	t.Helper()
	for _, child := range parse(t, src).Root().NamedChildren() {
		return child
	}
	return syntax.Node{}
}

func TestLookup(t *testing.T) {
	tests := []struct {
		src, path string
		defs      string // source of each definition's value, or its entry kind
		rest      string
	}{
		{`{ a = 1; }`, "a", "1", ""},
		{`{ "a" = 1; }`, "a", "1", ""},
		{`{ a.b = 1; a.c = 2; }`, "a.c", "2", ""},
		{`{ a.b = 1; a.c = 2; }`, "a", "binding binding", ""},
		{`{ a = { x = 1; }; a = { y = 2; }; }`, "a.y", "2", ""},
		{`{ a.b.z = 1; }`, "a.b", "binding", ""},
		{`{ a.b = 1; a = rec { c = ({ d = 2; }); }; }`, "a.c.d", "2", ""},
		{`{ inherit a; inherit (x) "b"; }`, "b", "inherit_from", ""},
		// The value is not a literal set, so the caller has to follow it.
		{`{ lib = import ./x.nix; }`, "lib.foo.bar", "import ./x.nix", "foo.bar"},
		{`{ a = x // { b = 1; }; }`, "a.b", "x // { b = 1; }", "b"},
		// The set is literal and has no such name.
		{`{ a = { b = 1; }; }`, "a.c", "{ b = 1; }", "c"},
		{`{ a = 1; }`, "b", "", "b"},
		{`{ }`, "a", "", "a"},
	}
	for _, tt := range tests {
		attr, rest := Of(top(t, tt.src)).Lookup(strings.Split(tt.path, "."))
		var defs []string
		if attr != nil {
			for _, d := range attr.Defs {
				if d.Value.IsZero() {
					defs = append(defs, d.Entry.Kind())
				} else {
					defs = append(defs, d.Value.Text())
				}
			}
		}
		if got := strings.Join(defs, " "); got != tt.defs || strings.Join(rest, ".") != tt.rest {
			t.Errorf("%s: Lookup(%s) = %q rest %q, want %q rest %q", tt.src, tt.path, got, rest, tt.defs, tt.rest)
		}
	}
}

func TestLiteralSets(t *testing.T) {
	for src, literal := range map[string]bool{
		`{ }`: true, `rec { a = 1; }`: true, `/*c*/ ((/*c*/ { a = 1; }))`: true,
		`x // { }`: false, `with x; { }`: false, `let a = 1; in { }`: false,
		`let { body = 1; }`: false, `x: { }`: false, `1`: false, ``: false, `(`: false,
	} {
		if got := Of(top(t, src)) != nil; got != literal {
			t.Errorf("Of(%q) is a set = %v, want %v", src, got, literal)
		}
	}
	for _, src := range []string{`let a.b = 1; a.c = 2; in a`, `let { a.b = 1; a.c = 2; body = a; }`} {
		if attr, rest := OfLet(top(t, src)).Lookup([]string{"a", "c"}); attr == nil || len(rest) > 0 {
			t.Errorf("OfLet(%q) does not have a.c", src)
		}
	}
	if OfLet(top(t, `{ a = 1; }`)) != nil {
		t.Error("OfLet accepted an attribute set")
	}
}

func TestIncomplete(t *testing.T) {
	for src, want := range map[string]bool{
		`{ a = 1; inherit b; c."d" = 1; }`: false,
		`{ ${x} = 1; }`:                    true,
		`{ inherit (x) ${y}; }`:            true,
		`{ a = 1; ??? }`:                   true,
		`{ a. = 1; }`:                      true,
		`{ a = 1 b = 2; }`:                 true,
		`{ a = 1 }`:                        true,
	} {
		if got := Of(top(t, src)).Incomplete; got != want {
			t.Errorf("%s: Incomplete = %v, want %v", src, got, want)
		}
	}
	attr, _ := Of(top(t, `{ a.${x} = 1; }`)).Lookup([]string{"a"})
	if attr == nil || !attr.Set.Incomplete {
		t.Error("a dynamic name does not mark the set that holds it")
	}
	if attr, _ := Of(top(t, `{ a. = 1; }`)).Lookup([]string{"a"}); attr != nil {
		t.Error("a half-typed path was read as a shorter one")
	}
}

func TestDuplicates(t *testing.T) {
	tests := []struct{ src, want string }{
		{`{ a = 1; a = 2; a = 3; }`, "a@9 a@16"},
		{`{ a = 1; "a" = 2; }`, "a@9"},
		{`{ a = 1; a.b = 2; }`, "a@9"},
		{`{ a . b = 1; a.b = 2; }`, "a.b@15"},
		{`{ a = { d = 3; }; a.d = 4; }`, "a.d@20"},
		{`{ a = 1; inherit a; }`, "a@17"},
		{`{ inherit a a; }`, "a@12"},
		{`let a = 1; a = 2; in a`, "a@11"},
		{`{ x = f { a = 1; a = 2; }; }`, "a@17"},
		{`{ ${x} = { a = 1; a = 2; }; }`, "a@18"},
		{`{ a = 1; a = { b = 1; b = 2; }; }`, "a@9 b@22"},
		{`{ x = { a = 1; a = 2; }; }`, "x.a@15"}, // once, not once per level
		// Legal.
		{`{ a = { x = 1; }; a = rec { y = 2; }; a.z = 3; }`, ""},
		{`{ ${x} = 1; ${x} = 2; }`, ""},
		{`{ x = { a = 1; }; y = { a = 1; }; }`, ""},
		// Too broken to say.
		{`{ a = 1; ??? a = 2; }`, ""},
		{`{ a = 1 a = 2; a = 3; }`, ""},
		{`{ a = { x = 1; }; ??? a = { x = 2; }; }`, ""},
		// An error elsewhere does not hide a certain one.
		{`{ ??? x = { a = 1; a = 2; }; }`, "x.a@19"},
	}
	for _, tt := range tests {
		tree := parse(t, tt.src)
		var got []string
		for _, d := range Duplicates(tree) {
			got = append(got, fmt.Sprintf("%s@%d", strings.Join(d.Path, "."), tree.OffsetAt(d.Name.Range().Start)))
		}
		if strings.Join(got, " ") != tt.want {
			t.Errorf("%s: duplicates = %q, want %q", tt.src, got, tt.want)
		}
		// Every duplicate at a place is in the answer for that place alone.
		for at := range len(tt.src) + 1 {
			touching := func(found []Duplicate) (names []string) {
				for _, d := range found {
					if r := d.Name.Range(); tree.OffsetAt(r.Start) <= at && at <= tree.OffsetAt(r.End) {
						names = append(names, fmt.Sprint(d.Path, r, d.First.Name.Range()))
					}
				}
				return names
			}
			if got, want := touching(DuplicatesNear(tree, at, at)), touching(Duplicates(tree)); !slices.Equal(got, want) {
				t.Errorf("%s: duplicates at %d = %q, want %q", tt.src, at, got, want)
			}
		}
	}
}

func TestAt(t *testing.T) {
	tests := []struct{ src, want string }{ // the cursor is at |
		{`let cfg|.net = 1; in cfg`, "cfg binding"},
		{`let cfg.n|et = 1; in cfg`, "net binding 1"},
		{`{ a = { "b|" = 2; }; }`, "b binding 2"},
		{`{ inherit (x) a |b; }`, "b inherit_from"},
		{`{ ${ { a| = 1; }.a } = 2; }`, "a binding 1"},
		{`{ a = |1; }`, ""},
		{`{ a = b|; }`, ""},
		{`{ ${a|} = 1; }`, ""},
		{`{ a|. = 1; }`, ""},
		{`{ a /* | */ = 1; }`, ""},
		{`|`, ""},
	}
	for _, tt := range tests {
		offset := strings.Index(tt.src, "|")
		tree := parse(t, strings.Replace(tt.src, "|", "", 1))
		got := ""
		if def, ok := At(tree, tree.PositionAt(offset)); ok {
			name, _ := def.Name.Static()
			got = strings.TrimSpace(name + " " + def.Entry.Kind() + " " + def.Value.Text())
		}
		if got != tt.want {
			t.Errorf("%s: At = %q, want %q", tt.src, got, tt.want)
		}
	}
}

func TestNilAndBrokenInput(t *testing.T) {
	Duplicates(nil)
	At(nil, syntax.Position{})
	Of(syntax.Node{}).Lookup(nil)
	if attr, rest := OfLet(syntax.Node{}).Lookup([]string{"a"}); attr != nil || len(rest) != 1 {
		t.Error("lookup in no set found something")
	}
	src := "{ a.\"b\\n${x}\" = rec { inherit (y) c ${''d''}; }; a = let { e.f = (1); body = e; }; ${\"g\"}.h = 2; }"
	for i := range len(src) {
		for _, broken := range []string{src[:i], src[i:], src[:i] + src[i+1:], src[:i] + "= {" + src[i:]} {
			tree := parse(t, broken)
			Duplicates(tree)
			tree.Walk(func(n syntax.Node) bool {
				Of(n).Lookup([]string{"a", "b"})
				OfLet(n)
				At(tree, n.Range().Start)
				return true
			})
		}
	}
}

// randomSet writes an attribute set that often repeats a name in one of its
// spellings.
func randomSet(r *rand.Rand, depth int) string {
	pick := func(options ...string) string { return options[r.Intn(len(options))] }
	name := func() string {
		n := pick("a", "b", "n")
		return pick(n, n, n, `"`+n+`"`, `${"`+n+`"}`, `${(/*c*/ "`+n+`")}`, "${''  "+n+"''}",
			`"\`+n+`"`, `"\${`+n+`}"`, `"$${`+n+`}"`, `"${"`+n+`"}"`, `${x.`+n+`}`, `""`)
	}
	var b strings.Builder
	b.WriteString("{ ")
	for range 1 + r.Intn(3) {
		if r.Intn(8) == 0 {
			b.WriteString("inherit " + pick("", "(x) ") + pick("a", "b", `"a"`, `${"b"}`) + "; ")
			continue
		}
		path := name()
		for r.Intn(3) == 0 {
			path += pick(".", " . ", " /*c*/ . ") + name()
		}
		value := "1"
		if depth > 0 && r.Intn(3) > 0 {
			value = fmt.Sprintf(pick("%s", "%s", "(%s)", "rec %s", "x // %s", "with x; %s", "[ %s ]"), randomSet(r, depth-1))
		}
		b.WriteString(path + " = " + value + "; ")
	}
	return b.String() + "}"
}

var nixDuplicate = regexp.MustCompile(`already defined at «string»:1:(\d+)\n\s+at «string»:1:(\d+):`)

// TestDuplicatesMatchNix compares Duplicates with Nix's own parser, both on
// whether a set is legal and on where the first duplicate is. When a name clashes
// both inside a set and with one merged into it, the two may blame opposite
// halves of the pair, so either position counts.
func TestDuplicatesMatchNix(t *testing.T) {
	nix := func(src string) (string, error) {
		out, err := exec.Command("nix-instantiate", "--parse", "-E", src).CombinedOutput()
		return string(out), err
	}
	if _, err := nix("{ }"); err != nil {
		t.Skipf("nix-instantiate is not usable: %v", err)
	}
	r := rand.New(rand.NewSource(7))
	sources := make(chan string)
	var wg sync.WaitGroup
	var mu sync.Mutex
	rejected := 0
	for range min(4, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for src := range sources {
				out, err := nix(src)
				match := nixDuplicate.FindStringSubmatch(out)
				if err != nil && match == nil {
					t.Errorf("%s: unexpected Nix error: %s", src, out)
					continue
				}
				tree, parseErr := syntax.Parse([]byte(src))
				if parseErr != nil {
					t.Error(parseErr)
					continue
				}
				var columns []string
				for _, d := range Duplicates(tree) {
					at := d.Entry
					if at.Kind() == "binding" {
						columns = append(columns, fmt.Sprint(at.Range().Start.Character+1))
					} else {
						columns = append(columns, fmt.Sprint(d.Name.Range().Start.Character+1))
					}
				}
				if match == nil && len(columns) > 0 || match != nil && !slices.ContainsFunc(match[1:], func(c string) bool { return slices.Contains(columns, c) }) {
					t.Errorf("%s\nduplicates at columns %v, Nix says %q", src, columns, match)
				}
				if match != nil {
					mu.Lock()
					rejected++
					mu.Unlock()
				}
			}
		})
	}
	const cases = 400
	for range cases {
		sources <- "x: a: b: " + randomSet(r, 2) // bound, so only duplicates are errors
	}
	close(sources)
	wg.Wait()
	if rejected < cases/10 || rejected > cases*9/10 {
		t.Errorf("Nix rejected %d of %d sets; the generator no longer covers both sides", rejected, cases)
	}
}

func BenchmarkSet(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000, 8000, 16000} {
		var src strings.Builder
		src.WriteString("{\n")
		for i := range n {
			fmt.Fprintf(&src, "a%d.b = %d;\n", i, i)
		}
		src.WriteString("}")
		tree := parse(b, src.String())
		node := tree.Root().NamedChildren()[0]
		last := []string{fmt.Sprintf("a%d", n-1), "b"}
		end := tree.PositionAt(strings.LastIndex(src.String(), "a"))
		for _, op := range []struct {
			name string
			run  func() bool
		}{
			{"Of", func() bool { return Of(node) != nil }},
			{"Duplicates", func() bool { return len(Duplicates(tree)) == 0 }},
			{"At", func() bool { _, ok := At(tree, end); return ok }},
		} {
			b.Run(fmt.Sprintf("%s/%d", op.name, n), func(b *testing.B) {
				for b.Loop() {
					if !op.run() {
						b.Fatal("wrong answer")
					}
				}
			})
		}
		set := Of(node)
		b.Run(fmt.Sprintf("Lookup/%d", n), func(b *testing.B) {
			for b.Loop() {
				if attr, _ := set.Lookup(last); attr == nil {
					b.Fatal("not found")
				}
			}
		})
	}
}
