package server

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datakeys"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gosource"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/gotests"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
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
	TrackLocks(source string, uses []project.LockUse) []project.LockChange
	TrackFiles(source string, stamps map[string]string)
	State() *project.State
}

// Result is what the client should see for one path.
type Result struct {
	URI         string
	Version     *int // nil unless the file is open
	Diagnostics []syntax.Diagnostic
	// UsesPackages reports that the diagnostics depend on the packages dataset.
	UsesPackages bool
	// UsesGoFiles reports that they depend on Go files.
	UsesGoFiles bool
	// UsesGoTests reports that they depend on the Go tests of the workspace.
	UsesGoTests bool
	// UsesOwn reports that they depend on the options of the workspace, and askOwn has
	// the names to look for in its files.
	UsesOwn bool
	askOwn  []string
	// UsesUnits reports that they depend on the systemd units of the workspace.
	UsesUnits bool

	// names is the signature of a closed file, and stamp the content it is for. A
	// file without a signature has the stamp 0.
	names symbols.Signature
	stamp symbols.Stamp

	// scripts are the texts of the shell scripts in an open file, if they are checked.
	scripts []string
	// then runs after the diagnostics are published. It must not block.
	then func()
}

// desired returns what the client should see for path: the diagnostics of the
// buffer if it is open, of the file on disk if it belongs to the workspace, and
// otherwise none. Cancellation is always an error, never a partial result. known may be
// nil.
func desired(ctx context.Context, disk keeper, known *fileCache, snap *Snapshot, path string) (Result, error) {
	result := address(snap, path)
	doc := snap.Open[path]
	// Opening and closing both run desired, so this keeps up with the editor. It
	// comes before Track and before the read: a file deleted while it was open is
	// not in any later change.
	disk.SetOpen(path, doc != nil)
	var file *facts.File
	if doc != nil {
		file = doc.File
	} else if inWorkspace(snap.Disk, path) {
		// Taken before the read, so a write meanwhile gives the file another one.
		if info, err := os.Stat(path); err == nil {
			result.stamp = symbols.SettledStamp(info)
		}
		content, leave, err := closedFiles.read(ctx, path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Result{}, err
		}
		if err == nil {
			defer leave()
			file = facts.NewFile(content).In(snap.Dialect)
		}
	}
	if file == nil {
		result.stamp = 0
		return result, nil
	}

	nixpkgs := snap.flakeOf(path)
	var key string // of the entry in known, if this file can have one
	result.UsesGoFiles = gosource.Applies(file.Content())
	// A saved result does not tell which Go files it is for.
	if doc == nil && !result.UsesGoFiles && (snap.Eval == nil || snap.Eval.path != path) {
		key = known.key(snap, nixpkgs, file.Content())
	}
	if saved, ok := known.find(key, nixpkgs); ok && noneAbroad(disk, path, saved) {
		if result.stamp != 0 {
			result.names = saved.names
		}
		result.UsesPackages = saved.usesPackages
		return result, ctx.Err()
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
	files := mistakes.FileRefs(tree)
	var data dataReads
	if datakeys.Applies(file.Content()) {
		data = dataReadsOf(tree, bindings, path)
	}
	found := disk.Track(path, slices.Concat(refs, files, data.refs))
	found, read, dataFiles := found[:len(refs)], found[len(refs):len(refs)+len(files)], found[len(refs)+len(files):]
	state := disk.State()
	if state == nil {
		state = &project.State{}
	}

	var diagnostics []syntax.Diagnostic
	if tree.Root().HasError() {
		result.stamp, key = 0, "" // only the tree can tell its symbols
		if diagnostics, err = syntaxDiagnostics(ctx, tree, nixpkgs.Options); err != nil {
			return Result{}, err
		}
	} else if result.stamp != 0 || key != "" {
		result.names = symbols.Sign(bindings, file.Content())
	}
	diagnostics = append(diagnostics, static.ImportDiagnostics(state, tree, found)...)
	diagnostics = append(diagnostics, untrackedFileDiagnostics(state, tree, found, read)...)
	if !tree.Root().HasError() {
		hashes := fetchers.LockedHashes(tree, bindings)
		if len(hashes) > 0 {
			key = "" // the diagnostics follow from the lock files and the last commit too
		}
		diagnostics = append(diagnostics, outdatedHashDiagnostics(tree, hashes, disk.TrackLocks(path, lockUses(hashes)))...)
	}
	diagnostics = append(diagnostics, static.BindingDiagnostics(bindings, tree)...)
	diagnostics = append(diagnostics, static.DialectDiagnostics(bindings, tree)...)
	if state.OwnsLock(path) {
		key = "" // see noneAbroad
		model, err := file.FlakeModel(ctx)
		if err != nil {
			return Result{}, err
		}
		// A missing or unreadable lock turns the lock checks off.
		lock := readLock(state.FlakeOf(path).Lock)
		diagnostics = append(diagnostics, flake.Publish(tree, model, lock, lock != nil)...)
		diagnostics = append(diagnostics, flake.DialectDiagnostics(snap.Dialect, tree, model)...)
	}
	loaded := func() *dataset.Snapshot[*packages.Index] {
		result.UsesPackages = true
		return nixpkgs.Packages
	}
	checks, err := snap.Open[path].check(ctx, path, file, nixpkgs.Options, nixpkgs.Releases, snap.Own, snap.Disk, loaded)
	if err != nil {
		return Result{}, err
	}
	if result.UsesOwn, result.askOwn = checks.usesOwn, checks.askOwn; result.UsesOwn {
		key = "" // the options of the workspace are in other files
	}
	if checks.usesUnits {
		result.UsesUnits, key = true, "" // so are its systemd units
	}
	for _, found := range checks.data {
		diagnostics = append(diagnostics, found.Diagnostic)
	}
	for _, found := range checks.mistakes {
		diagnostics = append(diagnostics, found.Diagnostic)
	}
	stamps := stampsOf(dataFiles)
	if len(data.refs) > 0 {
		key = "" // the diagnostics follow from the data files too
	}
	for _, found := range data.missing(tree, bindings, state, dataFiles) {
		diagnostics = append(diagnostics, found.Diagnostic)
	}
	tests, err := gotests.Check(ctx, tree, bindings, path, state, goTests)
	if err != nil {
		return Result{}, err
	}
	if result.UsesGoTests = tests.Uses; tests.Uses {
		key = "" // the diagnostics follow from Go files too
	}
	for _, found := range tests.Findings {
		diagnostics = append(diagnostics, found.Diagnostic)
	}
	maps.Copy(stamps, tests.Stamps)
	disk.TrackFiles(path, stamps)
	missing, err := missingPackages(ctx, state, file, path)
	if err != nil {
		return Result{}, err
	}
	for _, found := range missing {
		diagnostics = append(diagnostics, found.Diagnostic)
	}
	if p := snap.Eval; p != nil && p.path == path {
		if d, ok := p.diagnostic(file.Content()); ok {
			diagnostics = append(diagnostics, d)
		}
	}
	rules := ignore.Parse(tree)
	commands := missingCommands(tree, bindings, path, snap.Own, rules)
	diagnostics = append(diagnostics, commands.found...)
	if len(commands.asks) > 0 {
		result.UsesOwn, result.askOwn = true, append(slices.Clip(result.askOwn), commands.asks...)
		key = "" // other files can add packages
	}
	if doc != nil && snap.Shell != nil {
		scripts := shellcode.Find(tree)
		for _, s := range scripts {
			result.scripts = append(result.scripts, s.Text)
		}
		diagnostics = append(diagnostics, shellDiagnostics(tree, scripts, snap.Shell, rules)...)
	}
	result.Diagnostics = rules.Filter(append(diagnostics, rules.Unknown(codes.All())...))
	if len(result.Diagnostics) == 0 && ctx.Err() == nil {
		known.put(key, savedFile{refs: literalsOf(refs), files: literalsOf(files), names: result.names, usesPackages: result.UsesPackages}, nixpkgs)
	}
	return result, ctx.Err()
}

// noneAbroad reports whether the file at path, which has nothing to report by itself, has
// nothing to report about other files either. It may say no for one that has nothing.
func noneAbroad(disk keeper, path string, saved savedFile) bool {
	found := disk.Track(path, slices.Concat(refsOf(saved.refs), refsOf(saved.files)))
	state := disk.State()
	if state == nil {
		state = &project.State{}
	}
	if state.OwnsLock(path) {
		return false // its diagnostics follow from the lock too
	}
	for i, target := range found {
		if i < len(saved.refs) && (target.Exists == imports.Missing || static.ShouldWarnUntracked(state, target)) ||
			i >= len(saved.refs) && static.ShouldWarnUntrackedFile(state, target) {
			return false
		}
	}
	return true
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
		return Result{URI: doc.URI, Version: doc.Version}
	}
	uri, _ := vfs.PathToURI(path) // cannot fail for an absolute path
	return Result{URI: uri}
}

// inWorkspace reports whether path is a workspace file. state may be nil.
func inWorkspace(state *project.State, path string) bool {
	if state == nil {
		return false
	}
	_, found := slices.BinarySearch(state.Files, path)
	return found
}
