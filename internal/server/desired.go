package server

import (
	"context"
	"errors"
	"io/fs"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// keeper is the part of project.Keeper that desired uses. The Keeper owns the
// disk and git state and passes each change to Session.Update, one at a time and
// in order.
//
// A change can happen while a compute runs, and the snapshot the compute holds
// is then behind the disk. This invariant covers it:
//
//	desired takes import targets from Track, and after that the flake facts from
//	State, never from its snapshot. The Keeper installs a new state and collects
//	the sources to check against it in one critical section, and Track records
//	its source only while the state it answered from is current. So a state is
//	either installed before the record, and then desired has seen it, or after,
//	and then the change names the source if its answer differs.
//
// Delivery may be late. If the result is already out, the mark that the change
// causes runs the path again.
type keeper interface {
	SetOpen(source string, open bool)
	Track(source string, refs []imports.Ref) []imports.Import
	State() *project.State
}

// Result is what the client should see for one path.
type Result struct {
	URI         string
	Version     *int // nil unless the file is open
	Diagnostics []syntax.Diagnostic
}

// desired returns what the client should see for path: the diagnostics of the
// buffer if it is open, of the file on disk if it belongs to the workspace, and
// otherwise none. Cancellation is always an error, never a partial result.
func desired(ctx context.Context, disk keeper, snap *Snapshot, path string) (Result, error) {
	result := address(snap, path)
	doc := snap.Open[path]
	// Opening and closing both run desired, so this keeps up with the editor. It
	// comes before Track and before the read: a file deleted while it was open is
	// not in any later change.
	disk.SetOpen(path, doc != nil)
	var file *facts.File
	if doc != nil {
		file = doc.File
	} else if snap.Disk != nil && inWorkspace(snap.Disk, path) {
		content, err := vfs.ReadRegular(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Result{}, err
		}
		if err == nil {
			file = facts.NewFile(content)
		}
	}
	if file == nil {
		return result, nil
	}

	tree, err := file.Tree(ctx)
	if err != nil {
		return Result{}, err
	}
	refs, err := file.Refs(ctx)
	if err != nil {
		return Result{}, err
	}
	bindings, err := file.Scopes(ctx)
	if err != nil {
		return Result{}, err
	}
	found := disk.Track(path, refs)
	state := disk.State()
	if state == nil {
		state = &project.State{}
	}

	var diagnostics []syntax.Diagnostic
	broken := tree.Root().HasError()
	if broken {
		if diagnostics, err = syntaxDiagnostics(ctx, tree, snap.Options); err != nil {
			return Result{}, err
		}
	}
	diagnostics = append(diagnostics, importDiagnostics(state, path, tree, found)...)
	diagnostics = append(diagnostics, static.BindingDiagnostics(bindings, tree)...)
	if rel, ok := state.Rel(path); ok && rel == "flake.nix" {
		model, err := file.FlakeModel(ctx)
		if err != nil {
			return Result{}, err
		}
		// A missing or unreadable lock turns the lock checks off.
		lock, err := flake.ParseLock(state.Lock)
		diagnostics = append(diagnostics, flake.Publish(tree, model, lock, err == nil)...)
	}
	// Error recovery can reparent nodes and make a wrong option path, so a
	// broken tree gets no dataset diagnostics.
	if !broken {
		if data := snap.Options; data != nil {
			if data.ID.Exact {
				diagnostics = appendDataset(diagnostics, datadiag.OptionDiagnostics(tree, data.Index))
				diagnostics = appendDataset(diagnostics, datadiag.OptionTypeDiagnostics(tree, data.Index))
			}
		}
		loaded := func() *dataset.Snapshot[*packages.Index] { return snap.Packages }
		diagnostics = appendDataset(diagnostics, datadiag.PackageDiagnostics(tree, loaded))
		diagnostics = appendMistakes(diagnostics, findMistakes(tree, bindings, snap.Options))
	}
	result.Diagnostics = diagnostics
	return result, ctx.Err()
}

// syntaxDiagnostics returns the syntax errors of a broken tree, with the names of
// the options that fit where an error sits in an option path.
func syntaxDiagnostics(ctx context.Context, tree *syntax.Tree, data *dataset.Snapshot[*options.Index]) ([]syntax.Diagnostic, error) {
	repair, err := syntax.Repair(ctx, tree)
	if err != nil {
		return nil, err
	}
	found := scopes.SyntaxErrors(repair)
	diagnostics := make([]syntax.Diagnostic, len(found))
	for i, e := range found {
		diagnostics[i] = e.Diagnostic
	}
	if data == nil {
		return diagnostics, nil
	}
	return datadiag.EnrichSyntaxDiagnostics(tree, found, data.Index, diagnostics), nil
}

// address returns the empty Result for path. An open file goes to the URI the
// client used for it.
func address(snap *Snapshot, path string) Result {
	if doc := snap.Open[path]; doc != nil {
		version := doc.Version
		return Result{URI: doc.URI, Version: &version}
	}
	uri, _ := vfs.PathToURI(path) // cannot fail for an absolute path
	return Result{URI: uri}
}

// importDiagnostics hands found to static, which still takes edges. An edge
// cannot say "unknown", so an unknown target passes as present and tracked.
func importDiagnostics(state *project.State, path string, tree *syntax.Tree, found []imports.Import) []syntax.Diagnostic {
	edges := make([]imports.Edge, len(found))
	for i, target := range found {
		edges[i] = imports.Edge{
			SourcePath: path,
			Literal:    target.Literal,
			Range:      target.Range,
			TargetPath: target.Path,
			Exists:     target.Exists != imports.Missing,
			GitTracked: target.Git != imports.Untracked,
			ViaDefault: target.ViaDefault,
		}
	}
	workspace := project.Workspace{Root: state.Root, HasFlake: state.HasFlake, HasGit: true}
	return static.ImportDiagnostics(workspace, tree, edges)
}

func inWorkspace(state *project.State, path string) bool {
	_, found := slices.BinarySearch(state.Files, path)
	return found
}
