package server

import (
	"context"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

// checked is what the checks that need nixpkgs data found in one version of a file,
// with the data they used. It is immutable.
type checked struct {
	options      *dataset.Snapshot[*options.Index]
	releases     renamed.Releases
	packages     *dataset.Snapshot[*packages.Index]
	usesPackages bool // whether the file names one that needs the data
	own          *ownView
	usesOwn      bool     // whether the file has a read that depends on own
	askOwn       []string // the names that own should know
	usesUnits    bool     // whether a warning may depend on the systemd units in own

	data     []datadiag.Diagnostic
	mistakes []mistakes.Finding
}

// check returns what the checks find in the file at path with this data. d is the open document
// of the file, or nil. It keeps the last answer, because an editor asks for code actions
// each time the cursor moves. A file that needs the packages calls load every time.
func (d *Document) check(ctx context.Context, path string, file *facts.File, data *dataset.Snapshot[*options.Index], at renamed.Releases, own *ownView, disk *project.State, load func() *dataset.Snapshot[*packages.Index]) (*checked, error) {
	if d != nil {
		last := d.checked.Load()
		if last != nil && last.options == data && last.releases == at && (!last.usesPackages || last.packages == load()) && (!last.usesOwn && !last.usesUnits || last.own == own) {
			return last, nil
		}
	}
	tree, err := file.Tree(ctx)
	if err != nil {
		return nil, err
	}
	names, err := file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	c := &checked{options: data, releases: at, own: own}
	c.data = datasetDiagnostics(tree, data, at, sync.OnceValue(func() *dataset.Snapshot[*packages.Index] {
		c.packages, c.usesPackages = load(), true
		return c.packages
	}))
	if data != nil && data.ID.Exact && !tree.Root().HasError() {
		reads := own.checkReads(tree, names, data.Index, path)
		c.data = append(c.data, reads.Found...)
		c.usesOwn, c.askOwn = reads.UsesOwn, reads.Ask
	}
	c.mistakes = findMistakes(tree, names, data)
	if !tree.Root().HasError() {
		found, err := file.Units(ctx)
		if err != nil {
			return nil, err
		}
		var workspace *units.Index
		if own != nil {
			workspace = own.units
		}
		more, asks := mistakes.UnknownUnits(tree, path, found, workspace, sameFlake(disk, path))
		c.mistakes, c.usesUnits = append(c.mistakes, more...), asks
	}
	if d != nil {
		d.checked.Store(c)
	}
	return c, nil
}
