package symbols

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func signed(t *testing.T, names ...string) Signature {
	t.Helper()
	src := []byte("{ " + strings.Join(names, " = 1; ") + " = 1; }")
	tree, err := syntax.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	return Sign(scopes.Analyze(tree), src)
}

func TestRank(t *testing.T) {
	for _, test := range []struct {
		query, name string
		want        int
	}{
		{"zlib", "zlib", Exact},
		{"ZLIB", "zLib", Exact},
		{"zlib", "zlib-ng", Prefix},
		{"zlib", "libzlib", Inside},
		{"zlib", "zli", NoMatch},
		{"", "zlib", Exact},
		{"École", "éCOLE", Exact},
		{"b.c", "a.b.c", Inside},
	} {
		if got := NewQuery(test.query).Rank([]byte(test.name)); got != test.want {
			t.Errorf("%q in %q has rank %d, want %d", test.query, test.name, got, test.want)
		}
	}
}

// A signature may promise too much but never too little.
func TestSignatureNeverHidesAName(t *testing.T) {
	names := []string{"zlib", "Version", "version", "versions", "meta.license", "a", "ab", `"École x"`, `"日本"`, "buildInputs", "xbuildInputs"}
	r := rand.New(rand.NewPCG(1, 1))
	for range 300 {
		var some []string
		for range 1 + r.IntN(5) {
			some = append(some, names[r.IntN(len(names))])
		}
		s := signed(t, some...)
		for _, name := range some {
			name := []rune(name) // a symbol has the quotes in its name
			from := r.IntN(len(name))
			query := string(name[from : from+1+r.IntN(len(name)-from)])
			q := NewQuery(query)
			if got, want := s.rank(q), q.Rank([]byte(string(name))); got > want {
				t.Fatalf("the signature of %q gives %q rank %d, but %q has rank %d", some, query, got, string(name), want)
			}
		}
	}
	if got := signed(t, "zlib", "version").rank(NewQuery("openssl")); got != NoMatch {
		t.Errorf("openssl has rank %d in a file without it", got)
	}
}

// The index keeps the right signature for each file while files come and go.
func TestIndexFollowsFiles(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 2))
	var x Index
	want := map[string]int{} // the number in the name each file has
	var files []string
	for step := range 2000 {
		path := fmt.Sprintf("f%02d", r.IntN(40))
		i, found := slices.BinarySearch(files, path)
		switch r.IntN(4) {
		case 0:
			if !found {
				files = slices.Insert(slices.Clone(files), i, path)
			}
		case 1:
			if found {
				files = slices.Delete(slices.Clone(files), i, i+1)
				delete(want, path)
				x.Ranks(files, make([]Stamp, len(files)), NewQuery("x"))
			}
		case 2:
			if found {
				want[path] = step + 1
				x.Put(files, path, Stamp(step+1), signed(t, fmt.Sprintf("name%dx", step+1)))
			}
		case 3:
			if r.IntN(10) == 0 {
				x.Compact(files)
			}
		}
		if len(files) == 0 {
			continue
		}
		at := r.IntN(len(files))
		number := want[files[at]]
		stamps := make([]Stamp, len(files))
		stamps[at] = Stamp(number)
		ranks := x.Ranks(files, stamps, NewQuery(fmt.Sprintf("name%dx", number)))
		if expect := map[bool]uint8{true: Exact, false: Unknown}[number > 0]; ranks[at] != expect {
			t.Fatalf("step %d: %s has rank %d, want %d", step, files[at], ranks[at], expect)
		}
	}
	x.Compact(nil)
	if len(x.entries)+len(x.filters) > 0 {
		t.Errorf("an index of no files keeps %d entries and %d bytes", len(x.entries), len(x.filters))
	}
}
