package growth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax/syntaxtest"
	"github.com/wesleybaldwin/nix-lsp/internal/testkit/lspcheck"
)

const (
	// maxStepsPerByte is what one stage or request may cost for each byte of the
	// document, and freeSteps what it may cost for any document.
	maxStepsPerByte = 500
	freeSteps       = 5_000
	// maxMutated keeps corpus files small enough to mutate many of them.
	maxMutated = 20_000
)

// TestMutations breaks valid files a token or a few at a time, as typing does.
// Every analysis and request must survive that, with ranges inside the document
// and bounded work. NIXLS_MUTANTS sets how many mutants each file gets, and
// NIXLS_CORPUS adds files of the corpus.
func TestMutations(t *testing.T) {
	if !counting(t, time.Hour) {
		return
	}
	if _, err := syntax.Parse(nil); err != nil {
		t.Fatal(err)
	}
	// The server survives a panic in the background and only logs it.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	mutants := 3
	if text := os.Getenv("NIXLS_MUTANTS"); text != "" {
		var err error
		if mutants, err = strconv.Atoi(text); err != nil {
			t.Fatalf("NIXLS_MUTANTS: %v", err)
		}
	}
	samples := append(syntaxtest.Samples(t), corpusSamples(t)...)
	worst := map[string]float64{}
	for i, sample := range samples {
		for n := range mutants {
			rng := rand.New(rand.NewPCG(uint64(i), uint64(n)))
			source, edits := mutate(rng, sample.Src)
			failed := !t.Run(fmt.Sprintf("%s/%d", sample.Name, n), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { survive(t, rng, source, worst) })
				if strings.Contains(logged.String(), "panic") {
					t.Errorf("the server logged:\n%s", logged.String())
				}
				logged.Reset()
			})
			if failed {
				t.Logf("%s, mutant %d: %s\n%s", sample.Name, n, strings.Join(edits, ", "), source)
			}
		}
	}
	names := sortedKeys(worst)
	slices.SortStableFunc(names, func(a, b string) int { return int(worst[b] - worst[a]) })
	for _, name := range names[:min(5, len(names))] {
		t.Logf("most steps per byte: %.0f for %s", worst[name], name)
	}
}

// corpusSamples returns up to 40 files spread over the corpus.
func corpusSamples(t *testing.T) []syntaxtest.Sample {
	t.Helper()
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		return nil
	}
	var repos [][]string
	dirs, err := os.ReadDir(filepath.Join(corpus, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		var paths []string
		err := filepath.WalkDir(filepath.Join(corpus, "repos", dir.Name()), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && filepath.Ext(path) == ".nix" {
				paths = append(paths, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) > 0 {
			repos = append(repos, paths)
		}
	}
	rng := rand.New(rand.NewPCG(1, 0))
	var samples []syntaxtest.Sample
	for try := 0; len(samples) < 40 && try < 400 && len(repos) > 0; try++ {
		paths := repos[try%len(repos)]
		path := paths[rng.IntN(len(paths))]
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if tree, err := syntax.Parse(src); err != nil || tree.Root().HasError() || len(src) > maxMutated {
			continue
		}
		name, err := filepath.Rel(corpus, path)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, syntaxtest.Sample{Name: filepath.ToSlash(name), Src: src})
	}
	return samples
}

// piece matches what a mutation moves: words, numbers and signs, also those
// inside strings and comments.
var piece = regexp.MustCompile(`[\pL_][\pL\pN_'-]*|\pN+|''|\$\{|/\*|\*/|[^\s]`)

// mutate deletes, doubles or swaps one to three tokens of source. It also says
// what it did.
func mutate(rng *rand.Rand, source []byte) ([]byte, []string) {
	var edits []string
	for range 1 + rng.IntN(3) {
		tokens := piece.FindAllIndex(source, -1)
		if len(tokens) < 2 {
			break
		}
		i := rng.IntN(len(tokens) - 1)
		a, b := tokens[i], tokens[i+1]
		first, second := source[a[0]:a[1]], source[b[0]:b[1]]
		switch rng.IntN(3) {
		case 0:
			edits = append(edits, fmt.Sprintf("deleted %q at byte %d", first, a[0]))
			source = slices.Concat(source[:a[0]], source[a[1]:])
		case 1:
			edits = append(edits, fmt.Sprintf("doubled %q at byte %d", first, a[0]))
			source = slices.Concat(source[:a[1]], []byte(" "), source[a[0]:])
		case 2:
			edits = append(edits, fmt.Sprintf("swapped %q and %q at byte %d", first, second, a[0]))
			source = slices.Concat(source[:a[0]], second, source[a[1]:b[0]], first, source[b[1]:])
		}
	}
	return source, edits
}

// survive runs every stage and request on source, at random positions.
func survive(t *testing.T, rng *rand.Rand, source []byte, worst map[string]float64) {
	in := newInput(t, string(source))
	uri := in.uri(t)
	docs := map[string][]byte{uri: source}
	// No program may start: a bubble's clock cannot wait for one.
	in.send(t, lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{
		"settings": map[string]any{"nixls": map[string]any{"formatter": "nixls-test-no-such-program"}},
	})
	measure := func(name string, run func()) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("%s at %v: panic: %v\n%s", name, in.middle, r, debug.Stack())
			}
		}()
		before := steps.Load()
		run()
		count := steps.Load() - before
		if limit := int64(freeSteps + maxStepsPerByte*len(source)); count > limit {
			t.Errorf("%s at %v: %d steps for %d bytes, want at most %d", name, in.middle, count, len(source), limit)
		}
		worst[name] = max(worst[name], float64(count)/float64(len(source)+1))
	}
	ask := func(method string, params any) (answer json.RawMessage) {
		measure(method, func() {
			data, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			result, err := in.handler.Handle(context.Background(), method, data)
			// Only a rename that cannot be done is an error.
			var refused *lsp.ResponseError
			if err != nil && !(errors.As(err, &refused) && (refused.Code == -32602 || refused.Code == -32803)) {
				t.Errorf("%s at %v: %v", method, in.middle, err)
			}
			if answer, err = json.Marshal(result); err != nil {
				t.Fatal(err)
			}
			for _, problem := range lspcheck.Validate(uri, answer, docs) {
				t.Errorf("%s at %v: %v", method, in.middle, problem)
			}
		})
		return answer
	}
	for _, name := range sortedKeys(stages) {
		if !strings.Contains(name, "/") {
			in.middle = in.tree.PositionAt(rng.IntN(len(source) + 1))
			measure(name, func() { stages[name](in) })
		}
	}
	for range 3 {
		in.middle = in.tree.PositionAt(rng.IntN(len(source) + 1))
		end := in.tree.PositionAt(rng.IntN(len(source) + 1))
		start := in.middle
		if end.Line < start.Line || end.Line == start.Line && end.Character < start.Character {
			start, end = end, start
		}
		for _, method := range documentRequests {
			params := map[string]any{
				"textDocument": map[string]any{"uri": uri},
				"position":     at(in.middle),
				"positions":    []any{at(in.middle)},
				"newName":      "renamed",
				"range":        map[string]any{"start": at(start), "end": at(end)},
				"context":      map[string]any{"includeDeclaration": true},
			}
			answer := ask(method, params)
			switch method {
			case lsp.MethodTextDocumentCompletion:
				var list struct{ Items []any }
				_ = json.Unmarshal(answer, &list) // null when there is nothing to offer
				if len(list.Items) > 0 {
					ask(lsp.MethodCompletionItemResolve, list.Items[rng.IntN(len(list.Items))])
				}
			case lsp.MethodTextDocumentCodeAction:
				params["context"] = map[string]any{"only": []string{"source.removeUnused"}}
				ask(method, params)
			}
		}
	}
}

// documentRequests are the requests about one document.
var documentRequests = []string{
	lsp.MethodTextDocumentDocumentSymbol, lsp.MethodTextDocumentDefinition, lsp.MethodTextDocumentHover,
	lsp.MethodTextDocumentCompletion, lsp.MethodTextDocumentSignatureHelp, lsp.MethodTextDocumentDocumentHighlight,
	lsp.MethodTextDocumentReferences, lsp.MethodTextDocumentFoldingRange, lsp.MethodTextDocumentCodeAction,
	lsp.MethodTextDocumentFormatting, lsp.MethodTextDocumentDocumentLink, lsp.MethodTextDocumentPrepareRename,
	lsp.MethodTextDocumentRename, lsp.MethodTextDocumentSelectionRange, lsp.MethodTextDocumentCodeLens,
	lsp.MethodTextDocumentInlayHint,
}
