package server

import (
	"context"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
)

// unusedInputsFlake declares unused inputs in every form, and follows targets
// with typos.
const unusedInputsFlake = `{
  inputs = {
    used.url = "x";
    plain.url = "github:a/b"; # note
    set = { url = "c"; flake = false; };
    split.url = "d";
    split.inputs.used.follows = "usd";
    "quo ted".url = "e"; same.url = "f";
  };
  inputs.outer.url = "g";
  inputs.outer.inputs.used.follows = "useed/deep";
  outputs = { self, used }: { x = used; };
}
`

func tokenTexts(src string) []string {
	var out []string
	for _, tok := range syntax.Lex([]byte(src)) {
		out = append(out, src[tok.Start:tok.End])
	}
	return out
}

// isOneInputBinding reports whether tokens are exactly one "path = value;" whose
// path holds name.
func isOneInputBinding(tokens []string, name string) bool {
	depth, equals := 0, 0
	named := false
	for i, tok := range tokens {
		switch tok {
		case "{", "[", "(", "${":
			depth++
		case "}", "]", ")":
			depth--
		case "=":
			if depth == 0 {
				equals++
			}
		case ";":
			if depth == 0 && i != len(tokens)-1 {
				return false
			}
		}
		if equals == 0 {
			// An empty name has no token of its own between its quotes.
			named = named || tok == name || name == "" && tok == `"` && i > 0 && tokens[i-1] == `"`
		}
		if depth < 0 {
			return false
		}
	}
	return named && depth == 0 && equals == 1 && tokens[len(tokens)-1] == ";"
}

// TestOfferedEditsKeepOtherTokens breaks flake files in random places and applies
// every quick fix that is still offered. The tokens left must be the original
// ones, minus the target the title names, plus the insertion it names.
func TestOfferedEditsKeepOtherTokens(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	sources := []string{unusedInputsFlake}
	for _, sample := range syntaxtest.Samples(t) {
		if strings.HasSuffix(sample.Name, "flake.nix") {
			sources = append(sources, string(sample.Src))
		}
	}
	applied := map[string]int{}
	for i, source := range sources {
		rounds := 40
		if i < 3 {
			rounds = 250
		}
		tokens := syntax.Lex([]byte(source))
		for n := 0; n < rounds; n++ {
			src := source
			if tok := tokens[r.Intn(len(tokens))]; n%5 == 4 {
				src = source[:tok.End]
			} else if n > 0 {
				src = source[:tok.Start] + source[tok.End:]
			}
			if n%7 == 6 {
				src = strings.ReplaceAll(src, "\n", "\r\n")
			}
			for _, action := range offeredFlakeActions(t, src) {
				checkAction(t, src, action)
				verb, _, _ := strings.Cut(action.Title, " ")
				applied[verb]++
			}
		}
	}
	for _, verb := range []string{"Remove", "Add", "Change"} {
		if applied[verb] < 100 {
			t.Errorf("only %d %q actions checked", applied[verb], verb)
		}
	}
}

func offeredFlakeActions(t *testing.T, src string) []CodeAction {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	model := flake.AnalyzeInputs(tree)
	diagnostics := flake.Diagnostics(model, nil, false)
	all := tree.Root().Range()
	return append(unusedInputActions(ctx, model, diagnostics, tree, "u", all),
		danglingFollowsActions(ctx, model, diagnostics, tree, "u", all)...)
}

func checkAction(t *testing.T, src string, action CodeAction) {
	t.Helper()
	edits := action.Edit.Changes["u"]
	name := strings.Split(action.Title, "'")[1]
	fail := func(why string) {
		t.Helper()
		t.Fatalf("%s: %s\nedits %+v\n%s", action.Title, why, edits, src)
	}

	type span struct {
		start, end int
		text       string
	}
	var spans []span
	for _, e := range edits {
		spans = append(spans, span{offsetOf(t, src, e.Range.Start), offsetOf(t, src, e.Range.End), e.NewText})
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var want []string
	at := 0
	for _, s := range spans {
		removed := tokenTexts(src[s.start:s.end])
		inserted := tokenTexts(s.text)
		switch {
		case strings.HasPrefix(action.Title, "Remove "):
			if len(inserted) > 0 || !isOneInputBinding(removed, name) {
				fail("removes something else than one binding of the input")
			}
		case strings.HasPrefix(action.Title, "Add "):
			if len(removed) > 0 || !slices.Equal(inserted, []string{",", name}) {
				fail("does not insert just the name")
			}
		default:
			if len(removed) != 3 || removed[0] != `"` || removed[2] != `"` || !strings.HasPrefix(s.text, `"`+name) {
				fail("does not replace one string")
			}
		}
		want = append(append(want, tokenTexts(src[at:s.start])...), inserted...)
		at = s.end
	}
	want = append(want, tokenTexts(src[at:])...)

	after := applyEdits(t, src, edits)
	if got := tokenTexts(after); !slices.Equal(got, want) {
		fail("other tokens changed:\n" + after)
	}
	before, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := syntax.Parse([]byte(after))
	if err != nil {
		t.Fatal(err)
	}
	if edited.ErrorCount() > before.ErrorCount() {
		fail("adds a syntax error:\n" + after)
	}
}
