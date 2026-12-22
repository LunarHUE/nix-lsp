package syntax

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

// mutate cuts, deletes, doubles or overwrites a random piece of src.
func mutate(r *rand.Rand, src []byte) []byte {
	i := r.Intn(len(src))
	j := min(len(src), i+1+r.Intn(8))
	switch r.Intn(4) {
	case 0:
		return slices.Clone(src[:i])
	case 1:
		return slices.Concat(src[:i], src[j:])
	case 2:
		return slices.Concat(src[:j], src[i:])
	}
	odd := []string{"\"", "''", "${", "}", "/*", "#", "\\", "\x00", "\xff", "😀", "\r\n", ";", "=", "."}
	return slices.Concat(src[:i], []byte(odd[r.Intn(len(odd))]), src[j:])
}

// TestLexTotal: tokens are in order and in range, and only blanks lie between
// them, whatever the input.
func TestLexTotal(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, sample := range syntaxtest.Samples(t) {
		for n := 0; n < 200; n++ {
			src := sample.Src
			for range n % 4 {
				if len(src) > 0 {
					src = mutate(r, src)
				}
			}
			at := 0
			for _, tok := range Lex(src) {
				if tok.Start < at || tok.End <= tok.Start || tok.End > len(src) {
					t.Fatalf("%s: token %+v after offset %d of %d", sample.Name, tok, at, len(src))
				}
				if gap := bytes.Trim(src[at:tok.Start], " \t\r\n"); len(gap) > 0 {
					t.Fatalf("%s: %q before offset %d is in no token", sample.Name, gap, tok.Start)
				}
				at = tok.End
			}
			if rest := bytes.Trim(src[at:], " \t\r\n"); len(rest) > 0 {
				t.Fatalf("%s: %q at the end is in no token", sample.Name, rest)
			}
		}
	}
}

// TestRepairOnlyAddsSemicolons deletes a few ';' and other pieces. Repair must
// lower the error count or change nothing, and insert only ';' between tokens.
func TestRepairOnlyAddsSemicolons(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	broken, clean := 0, 0
	for _, sample := range syntaxtest.Samples(t) {
		var semis []int
		for _, tok := range Lex(sample.Src) {
			if tok.Kind == TokenPunct && string(sample.Src[tok.Start:tok.End]) == ";" {
				semis = append(semis, tok.Start)
			}
		}
		for n := 0; n < 24 && len(semis) > 0; n++ {
			src := slices.Clone(sample.Src)
			for range 1 + n%3 {
				src[semis[r.Intn(len(semis))]] = ' '
			}
			if n%4 == 3 {
				src = mutate(r, src)
			}
			res := repaired(t, string(src))
			before, after := res.original.ErrorCount(), res.Tree.ErrorCount()
			if before > 0 {
				broken++
			}
			if res.Status == RepairClean {
				clean++
			}
			if (len(res.Inserted) > 0) != (after < before) || (res.Status == RepairClean) != (after == 0 && before > 0) {
				t.Fatalf("%s: status %v, %d insertions, errors %d to %d\n%s", sample.Name, res.Status, len(res.Inserted), before, after, src)
			}
			if !bytes.Equal(res.Tree.content, insertSemicolons(src, res.Inserted)) {
				t.Fatalf("%s: the repaired content is not the original plus ';'", sample.Name)
			}
			ends := map[int]bool{}
			tokens := newTokenIndex(src)
			for i, tok := range tokens.tokens {
				ends[tok.End] = !tokens.inString[i]
			}
			for _, off := range res.Inserted {
				if !ends[off] {
					t.Fatalf("%s: ';' inserted at %d, inside a string or not after a token", sample.Name, off)
				}
			}
			if got, want := len(res.Diagnostics()), len(res.original.Diagnostics()); got != want {
				t.Fatalf("%s: repair changed %d diagnostics to %d", sample.Name, want, got)
			}
		}
	}
	if clean*2 < broken {
		t.Errorf("repaired only %d of %d broken files", clean, broken)
	}
}

// TestQuoteAttrRoundTrip: whatever the name, the parser reads one attribute and
// its value is the name.
func TestQuoteAttrRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pieces := []string{"a", "Z9", "-", "'", "_", ".", "$", "{", "}", "${", "$$", "\\", "\"", "''", "\n", "\r", "\t", " ", "é", "😀", "with", "or", "/*", "#", ";"}
	names := []string{"", "if", "inherit", "or", "true", "4ti2", "a'", "-a"}
	for range 1000 {
		name := ""
		for range 1 + r.Intn(5) {
			name += pieces[r.Intn(len(pieces))]
		}
		names = append(names, name)
	}
	unescape := func(s string) string {
		var out []byte
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				if at := bytes.IndexByte([]byte("nrt"), s[i]); at >= 0 {
					out = append(out, "\n\r\t"[at])
					continue
				}
			}
			out = append(out, s[i])
		}
		return string(out)
	}
	for _, name := range names {
		quoted := QuoteAttr(name)
		src := "{ " + quoted + " = 1; }"
		tree, err := Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		got := quoted
		if quoted[0] == '"' {
			got = unescape(quoted[1 : len(quoted)-1])
		}
		count := 0
		tree.Walk(func(n Node) bool {
			if n.Kind() == "interpolation" || n.Kind() == "attrpath" && len(n.NamedChildren()) != 1 {
				count += 2
			}
			if n.Kind() == "binding" {
				count++
			}
			return true
		})
		if tree.Root().HasError() || count != 1 || got != name {
			t.Errorf("%q written as %q reads back as %q, errors %v", name, quoted, got, tree.Root().HasError())
		}
	}
}
