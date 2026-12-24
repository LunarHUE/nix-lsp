package server

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
)

// TestCorpusOptionReads runs the check for misspelled option reads on every repository
// with the options that it declares itself. The corpus is working code, so each finding
// is wrong until somebody has looked at it.
func TestCorpusOptionReads(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the corpus gate")
	}
	var pins corpusPins
	readCorpusJSON(t, "pins.json", &pins)
	nixpkgs := pinnedOptions(t, corpus, pins)
	inParallel(slices.Sorted(maps.Keys(pins.Repos)), func(name string) {
		if name == "NixOS__nixpkgs" {
			return // its options are the list
		}
		found, files := findOptionReads(t, filepath.Join(corpus, "repos", name), nixpkgs)
		t.Logf("%-45s %4d files read options with a fallback", name, files)
		for _, place := range found {
			t.Errorf("%s/%s", name, place)
		}
	})
}

// findOptionReads returns what the check finds in a workspace, and how many files it had to
// look at closely.
func findOptionReads(t *testing.T, root string, nixpkgs *options.Index) (found []string, files int) {
	own, state, _ := readOwnOptions(t, root)
	own.names = map[string]map[string]bool{}
	pass := &ownPass{ctx: context.Background(), snap: &Snapshot{Disk: state}}
	for range 2 { // the first round only asks for names
		found, files = nil, 0
		view, asking := own.view(), map[string]bool{}
		for _, path := range state.Files {
			content, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			file := facts.NewFile(content)
			tree, err := file.Tree(context.Background())
			if err != nil || tree.Root().HasError() {
				continue
			}
			names, err := file.Scopes(context.Background())
			if err != nil {
				continue
			}
			reads := view.checkReads(tree, names, nixpkgs, path)
			if reads.UsesOwn {
				files++
			}
			for _, name := range reads.Ask {
				asking[name] = true
			}
			for _, d := range reads.Found {
				rel, _ := state.Rel(path)
				found = append(found, fmt.Sprintf("%s:%d:%d %s", rel, d.Range.Start.Line+1, d.Range.Start.Character+1, d.Message))
			}
		}
		pass.lookForNames(own.names, asking, nil, false)
	}
	return found, files
}
