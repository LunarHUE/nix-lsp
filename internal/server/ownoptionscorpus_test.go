package server

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxOwnUses is how many uses the test reads of one repository, so that a repository
// with thousands of generated files does not decide the result.
const maxOwnUses = 3000

// ownUses counts places that name an option.
type ownUses struct{ all, before, after int }

// ownUse is one of them. known is how many names of path the workspace's options have,
// without those of a submodule around it.
type ownUse struct {
	file  string
	line  int
	path  []string
	known int
	text  string
}

// TestCorpusOwnOptions counts how many uses of options that a repository declares
// itself get a hover, by `config.<path>` and in settings. A use counts if nixpkgs and
// home-manager have no option with that first name, and for a setting if the
// repository also declares or reads one with it. Groups of options do not count. NIXLS_SAMPLES names a file for some
// of the answers and some of the places without one, to judge them by hand.
func TestCorpusOwnOptions(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the corpus gate")
	}
	var pins corpusPins
	readCorpusJSON(t, "pins.json", &pins)
	nixpkgs := pinnedOptions(t, corpus, pins)
	repo := func(name string) string { return filepath.Join(corpus, "repos", name) }
	home, _, _ := readOwnOptions(t, repo("nix-community__home-manager"))
	foreign := map[string]bool{"assertions": true, "warnings": true, "_module": true, "lib": true}
	for _, list := range []*options.Index{nixpkgs, home.index.Load()} {
		for _, child := range list.Children(nil) {
			foreign[child.Name] = true
		}
	}
	var mu sync.Mutex
	var sum ownUses
	var hits, misses []string
	names := make(chan string)
	var workers sync.WaitGroup
	for range ownWorkers {
		workers.Go(func() {
			for name := range names {
				own, state, took := readOwnOptions(t, repo(name))
				options := 0
				if index := own.index.Load(); index != nil {
					options = index.Len()
				}
				var n ownUses
				var hit, miss []string
				for _, use := range findOwnUses(t, state, own, foreign) {
					n.all++
					if _, matched, ok := nixpkgs.LookupNearest(use.path); ok && len(matched) > 1 {
						n.before++
					}
					rel, _ := state.Rel(use.file)
					place := fmt.Sprintf("%s/%s:%d %s", name, rel, use.line+1, strings.Join(use.path, "."))
					if use.known > 0 {
						n.after++
						hit = append(hit, place+"\n"+use.text)
					} else {
						miss = append(miss, place)
					}
				}
				mu.Lock()
				t.Logf("%-45s %5d options in %v, %5d uses, %5d known before, %5d now", name, options, took.Round(time.Millisecond), n.all, n.before, n.after)
				sum.all, sum.before, sum.after = sum.all+n.all, sum.before+n.before, sum.after+n.after
				hits, misses = append(hits, someOf(hit, 3)...), append(misses, someOf(miss, 3)...)
				mu.Unlock()
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(pins.Repos)) {
		if name != "NixOS__nixpkgs" {
			names <- name
		}
	}
	close(names)
	workers.Wait()
	t.Logf("%d uses of own options, %d known before, %d now", sum.all, sum.before, sum.after)
	if sum.after*2 < sum.all {
		t.Errorf("only %d of %d uses of own options are known", sum.after, sum.all)
	}
	if name := os.Getenv("NIXLS_SAMPLES"); name != "" {
		var out strings.Builder
		for title, list := range map[string][]string{"MISS": misses, "HIT": hits} {
			for _, place := range list {
				_, _ = io.WriteString(&out, title+" "+place+"\n")
			}
		}
		if err := os.WriteFile(name, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// someOf returns at most n of list, the same ones each time.
func someOf(list []string, n int) []string {
	random := rand.New(rand.NewSource(1))
	random.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
	return list[:min(n, len(list))]
}

// pinnedOptions reads the list of nixpkgs options.
func pinnedOptions(t *testing.T, corpus string, pins corpusPins) *options.Index {
	for name := range pins.Data {
		if strings.Contains(name, "options") {
			file, err := os.Open(filepath.Join(corpus, "data", name))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			index, err := options.Parse(brotli.NewReader(file))
			if err != nil {
				t.Fatal(err)
			}
			return index
		}
	}
	t.Fatal("pins.json names no options data")
	return nil
}

// readOwnOptions does what the server does for the first question.
func readOwnOptions(t *testing.T, root string) (*ownOptions, *project.State, time.Duration) {
	keeper := project.NewKeeper(func(project.Change) {})
	defer keeper.Close()
	keeper.Start(root)
	if err := keeper.WaitIdle(context.Background()); err != nil {
		t.Error(err)
	}
	state := keeper.State()
	start := time.Now()
	pass := &ownPass{ctx: context.Background(), snap: &Snapshot{Disk: state}}
	pass.readAll()
	own := &ownOptions{files: pass.files}
	own.publishPlaces()
	own.update(nil, true)
	return own, state, time.Since(start)
}

// findOwnUses returns the uses in all files that have a first name of the repository.
// It looks from the top of the file for each place, so it leaves out large files.
// Those are lists of packages, not modules.
func findOwnUses(t *testing.T, state *project.State, own *ownOptions, foreign map[string]bool) []ownUse {
	var found []ownUse
	mine := map[string]bool{}
	for _, name := range state.Files {
		if len(found) >= maxOwnUses {
			break
		}
		content, err := os.ReadFile(name)
		if err != nil || len(content) >= 64<<10 {
			continue
		}
		file := facts.NewFile(content)
		tree, err := file.Tree(context.Background())
		if err != nil {
			continue
		}
		names, err := file.Scopes(context.Background())
		if err != nil {
			continue
		}
		tree.Walk(func(n syntax.Node) bool {
			reads := n.Kind() == "select_expression"
			if !reads && n.Kind() != "binding" {
				return true
			}
			segments := n.ChildByFieldName("attrpath").NamedChildren()
			value := syntax.Unwrap(n.ChildByFieldName("expression"))
			if len(segments) == 0 || !reads && value.Kind() == "attrset_expression" {
				return true
			}
			at := segments[len(segments)-1].Range().Start
			path, _, ok := names.OptionPathAt(tree, at)
			if !ok || len(path) == 0 || foreign[path[0]] {
				return true
			}
			if path[0] == "options" {
				if len(path) > 1 && !foreign[path[1]] {
					mine[path[1]] = true
				}
				return true
			}
			if len(path) < 2 {
				return true
			}
			if reads {
				mine[path[0]] = true
			}
			module := names.OptionModuleAt(tree, at)
			view := optionView{index: own.index.Load(), prefix: own.under(name, module)}
			if len(view.index.Children(view.path(path))) > 0 {
				return true // a group of options, which has no documentation
			}
			use := ownUse{file: name, line: at.Line, path: path}
			use.text, use.known = view.markdown(path)
			if use.known == 1 && view.prefix == nil && !module.TakesConfig && (!module.Whole || filepath.Base(name) == "flake.nix") {
				use.known = 0 // hover does not take this set for a module
			}
			found = append(found, use)
			return true
		})
	}
	return slices.DeleteFunc(found, func(use ownUse) bool { return !mine[use.path[0]] })
}
