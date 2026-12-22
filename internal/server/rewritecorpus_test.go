package server

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	rewriteFiles   = 1500
	rewritePlaces  = 30       // of each sort in a file
	rewriteMaxSize = 64 << 10 // each offered rewrite costs a parse of the file
	rewriteNix     = 8        // nix-instantiate reads one result in so many
)

// TestCorpusRewrites applies every rewrite the server offers at places in files
// spread over the corpus. No result may have a syntax error, a duplicate name or an
// undefined name that the file did not have.
func TestCorpusRewrites(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the corpus gate")
	}
	var pins corpusPins
	readCorpusJSON(t, "pins.json", &pins)
	_, index := loadCorpusData(t, corpus, pins)
	data := loadedStore(packagesSpec, index)
	var files []string
	if err := filepath.WalkDir(filepath.Join(corpus, "repos"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && filepath.Ext(path) == ".nix" {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sample []string
	for i := 0; i < len(files); i += max(1, len(files)/rewriteFiles) {
		sample = append(sample, files[i])
	}

	oracle := nixOracle{state: t.TempDir()}
	oracle.check(t)
	var mu sync.Mutex
	count := map[string]int{}
	add := func(what string) int {
		mu.Lock()
		defer mu.Unlock()
		count[what]++
		return count[what]
	}
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, t.TempDir())
	handler.session.Update(func(next *Snapshot) []string { next.Packages = data; return nil })

	inParallel(sample, func(path string) {
		source, err := os.ReadFile(path)
		if err != nil || len(source) > rewriteMaxSize {
			add("files too large or unreadable")
			return
		}
		tree, err := syntax.Parse(source)
		if err != nil || tree.Root().HasError() {
			add("files with syntax errors")
			return
		}
		add("files")
		src, uri, before := string(source), mustURI(t, path), problems(tree)
		openDocument(t, handler, uri, src)
		defer handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}))
		for _, at := range rewriteAt(tree) {
			add("places")
			for _, action := range requestCodeActions(t, handler, uri, at.Line, at.Character, at.Line, at.Character, []string{"refactor"}) {
				kind, _, _ := strings.Cut(action.Title, " '")
				kind = "offered: " + kind
				nth := add(kind)
				where := func(problem string) {
					t.Errorf("%s:%d: %s: %s", path, at.Line+1, action.Title, problem)
				}
				result := applyEdits(t, src, editsFor(t, action, uri))
				after, err := syntax.Parse([]byte(result))
				if err != nil || after.Root().HasError() {
					where("does not parse")
					continue
				}
				if result == src {
					where("changes nothing")
				}
				for problem, n := range problems(after) {
					if n > before[problem] {
						where("new " + problem)
					}
				}
				if nth%rewriteNix == 1 && oracle.accepts(source) {
					add("read by nix-instantiate")
					if !oracle.accepts([]byte(result)) {
						where("nix-instantiate rejects it")
					}
				}
			}
		}
	})
	for _, what := range slices.Sorted(maps.Keys(count)) {
		t.Logf("%6d %s", count[what], what)
	}
}

// rewriteAt returns up to rewritePlaces withs, lists and inherits of tree, and as many
// bindings, spread over the file.
func rewriteAt(tree *syntax.Tree) []syntax.Position {
	var names, bindings []syntax.Position
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "with_expression", "list_expression", "inherit", "inherit_from":
			names = append(names, n.Range().Start)
		case "binding":
			bindings = append(bindings, n.Range().Start)
		}
		return true
	})
	var places []syntax.Position
	for _, all := range [][]syntax.Position{names, bindings} {
		n := min(len(all), rewritePlaces)
		for i := range n {
			places = append(places, all[i*len(all)/n])
		}
	}
	return places
}

// problems counts the undefined names in tree by name, the names a `with` may provide
// not among them, and the errors in its bindings by code.
func problems(tree *syntax.Tree) map[string]int {
	file, found := scopes.Analyze(tree), map[string]int{}
	for _, ref := range file.References {
		if ref.Target == nil && !ref.WithUncertain {
			found["undefined name "+ref.Name] = 1 // one name may be written once for each use
		}
	}
	for _, d := range static.BindingDiagnostics(file, tree) {
		if d.Code != static.CodeUnusedBinding {
			found[d.Code]++
		}
	}
	return found
}
