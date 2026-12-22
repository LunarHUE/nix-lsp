package scopes

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

// TestAnalyzeMatchesPlain compares AnalyzeIn with analyzePlainly on whole files,
// on files cut off anywhere and on files with a piece missing, because the
// analysis must also agree on what it skips.
func TestAnalyzeMatchesPlain(t *testing.T) {
	sources := []string{
		"", "x", "a: b: a b c", "{ a, b ? a, ... }@args: args.a b", "args@{ a }: args",
		"{ a, a }: a", "a@{ a }: a", "x: { inherit x; inherit (x) y; y = y; }",
		"let a.b = 1; a.c = a; d = 2; a.e = 3; in a d", "rec { ${x} = 1; y = 2; ${y} = y; z = x; }",
		"let { body = x; x = 1; }", `rec { "a" = b; ${"b"} = a; "c${a}" = c; "d".e = d; }`,
		"with a; with b; x: x y map", "with (let a = 1; in a); a", "with rec { a = 1; }; let b = a; in b",
		"let inherit (builtins) map; inherit map; in map true", "{ # c\n a /* c */ . b = /* c */ c; }",
		"with", "with a", "with a;", "with ; b", "let a = ; in a", "let in", "{ = 1; }", "{ a. = 1; }", "{ a b = 1; }",
		"let a = 1; b", "{ inherit ; }", "{ inherit ( ; }", "rec { a = b c = d; }", "{ a, b ? }: a", ": x", "{ x = with a; }",
	}
	// Deeper than analyzer.path has room for, and back.
	deep := strings.Repeat("x: { a = x; b = with x; rec { y = x a; z = [ ", 20) + "x y" + strings.Repeat(" ] y; inherit x; }; c = x; }", 20)
	sources = append(sources, deep, "["+deep+" "+deep+"]")
	for _, n := range []int{maxSearched, maxSearched + 1, 100} {
		var src strings.Builder
		src.WriteString("let ")
		for i := range n {
			fmt.Fprintf(&src, "a%d = a%d; a%d.x = let a%d = b; in a%d; ", i, n-i, i/2, i, i)
		}
		src.WriteString("in { b ? a1 }: a0 a1 b")
		sources = append(sources, src.String())
	}
	for _, sample := range syntaxtest.Samples(t) {
		src := string(sample.Src)
		sources = append(sources, src)
		for i := 0; i < len(src); i += 7 {
			sources = append(sources, src[:i], src[:i]+src[min(len(src), i+5):])
		}
	}
	old, err := dialect.Parse("2.3")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range sources {
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []dialect.Dialect{{}, old} {
			if diff := difference(AnalyzeIn(d, tree), analyzePlainly(d, tree)); diff != "" {
				t.Fatalf("%s\nin %q", diff, src)
			}
		}
	}
	if diff := difference(Analyze(nil), analyzePlainly(dialect.Dialect{}, nil)); diff != "" {
		t.Errorf("no tree: %s", diff)
	}
}

// TestCorpusMatchesPlain is TestAnalyzeMatchesPlain on every file under
// $NIXLS_CORPUS/repos, whole and cut in the middle.
func TestCorpusMatchesPlain(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	paths := make(chan string)
	var files int
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for path := range paths {
				src, err := os.ReadFile(path)
				if err != nil {
					t.Error(err)
					continue
				}
				for _, src := range [][]byte{src, src[:len(src)/2]} {
					tree, err := syntax.Parse(src)
					if err != nil {
						t.Errorf("%s: %v", path, err)
						continue
					}
					file := Analyze(tree)
					if diff := difference(file, analyzePlainly(dialect.Dialect{}, tree)); diff != "" {
						t.Errorf("%s, first %d bytes: %s", path, len(src), diff)
					}
					// A block of the wrong size costs memory and nothing else, so only this
					// notices it.
					n := count(tree)
					got := counts{len(file.Scopes), len(file.Bindings), n.variables, len(file.References)}
					if !tree.Root().HasError() && got != n {
						t.Errorf("%s: counted %+v, got %+v", path, n, got)
					}
				}
			}
		})
	}
	err := filepath.WalkDir(filepath.Join(dir, "repos"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && filepath.Ext(path) == ".nix" {
			files++
			paths <- path
		}
		return err
	})
	close(paths)
	group.Wait()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d files", files)
}

// difference describes the first difference between two analyses of one tree, ""
// if there is none. Every pointer has to lead to the object at the same place.
func difference(got, want *File) string {
	if got.Dialect != want.Dialect || got.body != want.body {
		return "another dialect or body"
	}
	g, w := numbered(got), numbered(want)
	if len(got.Scopes) != len(want.Scopes) || len(got.Bindings) != len(want.Bindings) || len(got.References) != len(want.References) {
		return fmt.Sprintf("got %d scopes, %d bindings, %d references, want %d, %d, %d", len(got.Scopes), len(got.Bindings),
			len(got.References), len(want.Scopes), len(want.Bindings), len(want.References))
	}
	if g.scopes[got.Root] != w.scopes[want.Root] {
		return "another root"
	}
	for i, a := range got.Scopes {
		b := want.Scopes[i]
		if a.Kind != b.Kind || a.Range != b.Range || a.Env != b.Env || g.scope(a.Parent) != w.scope(b.Parent) ||
			g.all(a.Bindings) != w.all(b.Bindings) {
			return fmt.Sprintf("scope %d: got %+v, want %+v", i, *a, *b)
		}
	}
	for i, a := range got.Bindings {
		if x, y := g.describe(a), w.describe(want.Bindings[i]); x != y {
			return fmt.Sprintf("binding %d: got %s, want %s", i, x, y)
		}
	}
	for i, a := range got.References {
		b := want.References[i]
		if a.Name != b.Name || a.Range != b.Range || a.WithUncertain != b.WithUncertain || a.FromInherit != b.FromInherit ||
			g.scope(a.Scope) != w.scope(b.Scope) || (a.Target == nil) != (b.Target == nil) {
			return fmt.Sprintf("reference %d: got %+v, want %+v", i, *a, *b)
		}
		if a.Target == nil {
			continue
		}
		if x, y := g.binding(a.Target), w.binding(b.Target); x != y {
			return fmt.Sprintf("reference %d to %s: got target %s, want %s", i, a.Name, x, y)
		}
	}
	return ""
}

// numbers gives the place of every object in its File.
type numbers struct {
	scopes     map[*Scope]int
	bindings   map[*Binding]int
	references map[*Reference]int
	// builtins holds what is known about each builtin so far, since a File does
	// not list them.
	builtins map[*Binding]string
}

func numbered(f *File) numbers {
	n := numbers{map[*Scope]int{}, map[*Binding]int{}, map[*Reference]int{}, map[*Binding]string{}}
	for i, s := range f.Scopes {
		n.scopes[s] = i
	}
	for i, b := range f.Bindings {
		n.bindings[b] = i
	}
	for i, r := range f.References {
		n.references[r] = i
	}
	return n
}

func (n numbers) scope(s *Scope) int {
	if i, ok := n.scopes[s]; ok || s == nil {
		return i - len(n.scopes)
	}
	return -2 * len(n.scopes) // not in the file
}

// binding identifies b: its place, or everything about it if it is a builtin.
func (n numbers) binding(b *Binding) string {
	if i, ok := n.bindings[b]; ok {
		return fmt.Sprint(i)
	}
	if _, ok := n.builtins[b]; !ok {
		n.builtins[b] = "" // it is its own definition
		n.builtins[b] = n.describe(b)
	}
	return n.builtins[b]
}

func (n numbers) all(list []*Binding) string {
	var out strings.Builder
	for _, b := range list {
		fmt.Fprintf(&out, "%s ", n.binding(b))
	}
	return out.String()
}

func (n numbers) describe(b *Binding) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%q %q %v %v %v %v scope %d value %v %v entry %v %v", b.Name, b.AttrPath, b.NameRange, b.Kind, b.Dynamic, b.Dotted,
		n.scope(b.DefScope), b.Value.Kind(), b.Value.Range(), b.entry.Kind(), b.entry.Range())
	if b.Var == nil {
		return out.String()
	}
	if b.Var.Defs[0] != b {
		// Every definition shares the variable that the first one describes.
		fmt.Fprintf(&out, " also %s same %v", n.binding(b.Var.Defs[0]), b.Var.Defs[0].Var == b.Var)
		return out.String()
	}
	fmt.Fprintf(&out, " defs %s refs", n.all(b.Var.Defs))
	for _, r := range b.Var.Refs {
		i, ok := n.references[r]
		fmt.Fprintf(&out, " %d %v", i, ok)
	}
	return out.String()
}

// TestListsDoNotOverlap appends to every list that shares memory with another
// one. The other one must not change.
func TestListsDoNotOverlap(t *testing.T) {
	src := "{ x, y }: let a = x; b.c = y; b.d = a; in rec { e = a b x; f = e; }"
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	file := Analyze(tree)
	for _, s := range file.Scopes {
		_ = append(s.Bindings, nil)
	}
	for _, b := range file.Bindings {
		if b.Var != nil {
			_, _ = append(b.Var.Defs, nil), append(b.Var.Refs, nil)
		}
	}
	if diff := difference(file, analyzePlainly(dialect.Dialect{}, tree)); diff != "" {
		t.Error(diff)
	}
}

// TestAllocations pins what the analysis of a file allocates. Its objects are in
// a fixed number of blocks, so the count may grow only with the number of sets
// and parameter lists, whose children come as a list.
func TestAllocations(t *testing.T) {
	repeat := func(n int, unit string) string {
		var out strings.Builder
		for i := range n {
			out.WriteString(strings.ReplaceAll(unit, "#", fmt.Sprint(i)))
		}
		return out.String()
	}
	for _, test := range []struct {
		name string
		src  func(n int) string
		// most is the limit on allocations for each binding.
		most float64
	}{
		{"attributes", func(n int) string { return "{ " + repeat(n, "a# = 1; ") + "}" }, 0.05},
		{"dotted attributes", func(n int) string { return "{ " + repeat(n, "a.b.c# = [ 1 2 3 ]; ") + "}" }, 0.05},
		{"variables", func(n int) string { return "let " + repeat(n, "a# = f a0 \"${a#}\"; ") + "in a0" }, 0.1},
		{"inherited", func(n int) string { return "x: { inherit " + repeat(n, "a# ") + "; }" }, 0.05},
		{"parameters", func(n int) string { return "{ " + repeat(n, "a# ? a0, ") + "... }: a0" }, 0.1},
		{"functions", func(n int) string { return "[ " + repeat(n, "(a#: a#) ") + "]" }, 0.05},
		// The list of the one entry in each set.
		{"nested sets", func(n int) string { return "[ " + repeat(n, "{ a = x: x; } ") + "]" }, 0.55},
	} {
		tree, err := syntax.Parse([]byte(test.src(2000)))
		if err != nil {
			t.Fatal(err)
		}
		bindings := len(Analyze(tree).Bindings)
		allocs := testing.AllocsPerRun(5, func() { Analyze(tree) })
		if per := allocs / float64(bindings); bindings < 2000 || per > test.most {
			t.Errorf("%s: %.0f allocations for %d bindings, %.3f each, want at most %.2f", test.name, allocs, bindings, per, test.most)
		}
	}

	// A comment between inherited names is not a name, and the uses in a computed
	// one, which Nix rejects, are not analyzed.
	for src, variables := range map[string]int{
		"x: let inherit (x) a # c\n b /* c */; in { inherit a /* c */ b; }": 3,
		"let a = 1; in { inherit ${a} \"\" \"b\"; }":                        1,
	} {
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		file := Analyze(tree)
		if got, want := count(tree), (counts{len(file.Scopes), len(file.Bindings), variables, len(file.References)}); got != want {
			t.Errorf("%s: counted %+v, want %+v", src, got, want)
		}
	}

	tree, err := syntax.Parse([]byte("{ lib, stdenv }: stdenv.mkDerivation { pname = \"a\"; version = \"1\"; meta.license = lib.licenses.mit; }"))
	if err != nil {
		t.Fatal(err)
	}
	// It is 13, and 16 with the race detector.
	if allocs := testing.AllocsPerRun(100, func() { Analyze(tree) }); allocs > 16 {
		t.Errorf("%.0f allocations for a small package, want at most 16", allocs)
	}
}

// TestObjectSizes notices a field that makes every binding or use larger. Raise a
// limit only for a field worth that much in every file.
func TestObjectSizes(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("the limits are for 64 bits")
	}
	for _, object := range []struct {
		name       string
		size, most uintptr
	}{
		{"Binding", unsafe.Sizeof(Binding{}), 120},
		{"Reference", unsafe.Sizeof(Reference{}), 72},
		{"Variable", unsafe.Sizeof(Variable{}), 48},
		{"Scope", unsafe.Sizeof(Scope{}), 88},
	} {
		if object.size > object.most {
			t.Errorf("a %s has %d bytes, want at most %d", object.name, object.size, object.most)
		}
	}
}
