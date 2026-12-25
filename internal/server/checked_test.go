package server

import (
	"context"
	"reflect"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

// TestChecksFollowTheirData asks one open document with one kind of data after the
// other. It must keep an answer, but only for the data that the answer is from.
func TestChecksFollowTheirData(t *testing.T) {
	opts, pkgs := loadDatasets(t)
	guess := &dataset.Snapshot[*packages.Index]{Index: pkgs.Index} // not exact, so no name is unknown
	type data struct {
		options  *dataset.Snapshot[*options.Index]
		releases renamed.Releases
		packages *dataset.Snapshot[*packages.Index]
	}
	const plain = `{ config, ... }: { networking.firewal.enable = true; }`
	const both = `{ config, pkgs, ... }: { networking.firewal.enable = true; x = pkgs.htoop; y = pkgs.hto; z = a == null || a.b; }`
	for _, text := range []string{plain, both} {
		file := facts.NewFile([]byte(text))
		doc := &Document{File: file}
		answers := map[int]bool{}
		for _, d := range []data{
			{}, {options: opts}, {options: opts, packages: pkgs}, {options: opts, packages: guess}, {packages: pkgs},
			{options: opts, packages: pkgs}, {options: opts, packages: pkgs, releases: renamed.Releases{NixOS: 1}}, {},
		} {
			ask := func(doc *Document) (*checked, bool) {
				asked := false
				got, err := doc.check(context.Background(), "/a.nix", file, d.options, d.releases, nil, nil, func() *dataset.Snapshot[*packages.Index] {
					asked = true
					return d.packages
				})
				if err != nil {
					t.Fatal(err)
				}
				return got, asked
			}
			want, needed := ask(nil)
			got, asked := ask(doc)
			if !reflect.DeepEqual(got.data, want.data) || !reflect.DeepEqual(got.mistakes, want.mistakes) {
				t.Errorf("%s with %+v: got %+v, want %+v", text, d, got, want)
			}
			if got.releases != d.releases {
				t.Errorf("%s: the answer is for the releases %v, want %v", text, got.releases, d.releases)
			}
			again, askedAgain := ask(doc)
			if again != got {
				t.Errorf("%s with %+v: the checks ran twice for the same data", text, d)
			}
			// The session needs to know which files depend on the packages.
			if needed != (text == both) || asked != needed || askedAgain != needed {
				t.Errorf("%s with %+v: asked for the packages: %v, then %v, want %v", text, d, asked, askedAgain, text == both)
			}
			answers[len(got.data)] = true
		}
		if len(answers) < 2 {
			t.Errorf("%s: every kind of data gave the same number of findings", text)
		}
	}
}
