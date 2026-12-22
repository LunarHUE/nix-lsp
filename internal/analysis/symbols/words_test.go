package symbols

import (
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The words of a file have every static name and path of its tree, however the source
// spells them.
func TestWordsHideNothing(t *testing.T) {
	names := []string{
		"zlib", "version", "Version", "a'b", "_x-1", "or", "self", "outputs", `"a-b"`, `"a b"`, `"a\-b"`, `"\"q\""`, `"a\nb"`, `"\n a"`, `" a"`, `"é"`, `""`,
		`"$$"`, `"a\\b"`, `"1.2+3"`, `"''"`, `"a.b"`, `${"zlib"}`, `${''zlib''}`, "${''\n  lib-2\n''}", "${''a'''b''}", "${''x''\\y''}", `"` + strings.Repeat("long", 12) + `"`,
	}
	paths := []string{"./.", "../..", "./a", "../a/b.nix", "./default.nix", "../x/default.nix", "./a/..", "./a/../b", "./a+b", "./" + strings.Repeat("d", 50), "../../default.nix"}
	r := rand.New(rand.NewPCG(3, 3))
	for range 500 {
		var b strings.Builder
		for i := range 1 + r.IntN(6) {
			fmt.Fprintf(&b, "%s.k%d = x.%s or %s; ", names[r.IntN(len(names))], i, names[r.IntN(len(names))], paths[r.IntN(len(paths))])
		}
		src := []byte("{ " + b.String() + "}")
		tree, err := syntax.Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		if tree.Root().HasError() {
			t.Fatalf("broken source: %s", src)
		}
		words := WordsOf(src)
		tree.Walk(func(n syntax.Node) bool {
			for _, attr := range syntax.AttrPathOf(n.ChildByFieldName("attrpath")) {
				if name, ok := attr.Static(); ok && !words.Has(NameWord(name)) {
					t.Fatalf("no word for the name %q in %s", name, src)
				}
			}
			if n.Kind() == "path_expression" {
				source := "/w/s/t/file.nix"
				target := path.Join(path.Dir(source), n.Text())
				// The word can be the name of the target, or dots if the target is
				// around the source.
				rel, _ := filepath.Rel(strings.TrimSuffix(target, "/default.nix"), source)
				if !words.Has(PathWord(target)) && !(filepath.IsLocal(rel) && words.Has(Dots)) {
					t.Fatalf("no word for the path %s in %s", n.Text(), src)
				}
			}
			return true
		})
	}
	if words := WordsOf([]byte("{ zlib = ./a.nix; } # openssl ./b.nix")); words.Has(NameWord("openssl")) || words.Has(PathWord("b.nix")) || words.Has(NameWord("version")) {
		t.Error("a file has the words of a comment, or a common word that it lacks")
	}
}

func TestFlakeWord(t *testing.T) {
	for src, want := range map[string]bool{
		"{ self }: self.packages":     true,
		"inputs: inputs.\"self\".x":   true,
		"{ outputs, ... }: outputs.a": true,
		"{ outputs = [ 1 ]; }":        false,
		"{ a = selfless; }":           false,
	} {
		if got := WordsOf([]byte(src)).Has(Flake); got != want {
			t.Errorf("%s has the word Flake: %v, want %v", src, got, want)
		}
	}
}
