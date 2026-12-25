package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	// datasetTTL is how long a cached dataset is served before the next download.
	datasetTTL = 7 * 24 * time.Hour
	// datasetTimeout bounds one download attempt. It leaves room for the roughly
	// 10 MB packages body on a slow line.
	datasetTimeout = 5 * time.Minute
	// nestedLinger is how long the data of a nested flake at least stays after its
	// last file closes, so that going back and forth does not load it again.
	nestedLinger = 2 * time.Minute
)

// The size limits are about 2.5 times the largest published file, or more. The
// minimums are far below every published file and only catch a body that is JSON
// but not the dataset.
var (
	optionsSpec = dataset.Spec[*options.Index]{
		Kind: "options", Version: options.FormatVersion, Min: 5_000, MaxBytes: 64 << 20,
		TTL: datasetTTL, Timeout: datasetTimeout,
		Decode: options.Parse, Restore: options.Open,
	}
	packagesSpec = dataset.Spec[*packages.Index]{
		Kind: "packages", Version: packages.FormatVersion, Min: 10_000, MaxBytes: 1 << 30,
		TTL: datasetTTL, Timeout: datasetTimeout,
		Decode: packages.ParseStream, Restore: packages.Open,
	}
)

// initializeDatasetParams holds the dataset settings of the initialize request.
// Each is "off", the path of an uncompressed file in the published format, or ""
// to download the data for the project's nixpkgs channel.
type initializeDatasetParams struct {
	InitializationOptions struct {
		OptionsPath  string `json:"optionsPath"`
		PackagesPath string `json:"packagesPath"`
	} `json:"initializationOptions"`
}

// EnableOptionsDownload lets both datasets, options and packages, download their
// data when the client names no file. Without it a handler never uses the network
// or the user's cache directory. Call it before the initialize request.
func (h *Handler) EnableOptionsDownload() {
	dir, err := os.UserCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "nixls: datasets are not cached: %v\n", err)
	} else {
		dir = filepath.Join(dir, "nixls")
		h.files.dir = filepath.Join(dir, "files")
	}
	h.openDatasets(dataset.Channels(http.DefaultClient), dir)
}

// openDatasets creates the stores. A nil fetch turns downloads off.
func (h *Handler) openDatasets(fetch dataset.Fetcher, dir string) {
	h.download = fetch != nil
	h.options = dataset.New(optionsSpec, fetch, dir, h.datasetsChanged)
	h.packages = dataset.New(packagesSpec, fetch, dir, h.datasetsChanged)
	h.nestedOptions = dataset.NewPool(optionsSpec, fetch, dir, nestedLinger, h.poolHooks(func(f *flakeData) dataset.ID { return f.want.Options }))
	h.nestedPackages = dataset.NewPool(packagesSpec, fetch, dir, nestedLinger, h.poolHooks(func(f *flakeData) dataset.ID { return f.want.Packages }))
}

// poolHooks tells a pool of nested data which channels open files use. id picks the
// kind of data.
func (h *Handler) poolHooks(id func(*flakeData) dataset.ID) dataset.PoolHooks {
	return dataset.PoolHooks{
		Changed: h.datasetsChanged,
		InUse: func(channel string) (used bool) {
			h.openFlakes(func(f *flakeData) { used = used || id(f).Channel == channel })
			return used
		},
		Dropped: func() {
			h.datasetsChanged()
			returnMemory()
		},
	}
}

// configureDatasets applies the client's settings. It runs before workspace
// discovery, whose result picks the channel for the datasets the client did not
// set. Nothing loads until a request needs it.
func (h *Handler) configureDatasets(params json.RawMessage) {
	// A mistake in these settings must not keep the server from starting.
	var settings initializeDatasetParams
	if json.Unmarshal(params, &settings) != nil {
		settings = initializeDatasetParams{}
	}
	h.datasetMu.Lock()
	defer h.datasetMu.Unlock()
	h.autoOptions = h.download && settings.InitializationOptions.OptionsPath == ""
	h.autoPackages = h.download && settings.InitializationOptions.PackagesPath == ""
	if path := settings.InitializationOptions.OptionsPath; path != "" && path != "off" {
		h.options.WantFile(path)
	}
	if path := settings.InitializationOptions.PackagesPath; path != "" && path != "off" {
		h.packages.WantFile(path)
	}
}

// selectChannels points the downloaded datasets at the channel named by content,
// the project's flake.lock. The Keeper calls it for each change, in order.
func (h *Handler) selectChannels(content []byte) {
	h.datasetMu.Lock()
	defer h.datasetMu.Unlock()
	h.selected = true
	h.wantChannels(content)
}

// wantChannels needs h.datasetMu held.
func (h *Handler) wantChannels(content []byte) {
	// Without a readable lock the channel is a guess, which the ID says.
	channels := flake.NixpkgsChannels(readLock(content))
	// A nested flake on the same channel uses the root's data from here on.
	if h.autoOptions {
		h.options.Want(channels.Options)
		h.nestedOptions.Drop(channels.Options.Channel)
	}
	if h.autoPackages {
		h.packages.Want(channels.Packages)
		h.nestedPackages.Drop(channels.Packages.Channel)
	}
}

// loadEarly selects the channels while the Keeper still lists the files, so that a
// file the user opens at once has answers. It loads the options if the workspace has
// a flake.nix. Checking that file needs them anyway, so this asks for nothing new.
func (h *Handler) loadEarly(start string) {
	if start == "" {
		return
	}
	root, err := project.DetectRoot(start)
	if err != nil {
		return
	}
	h.session.Go(func(context.Context) { h.files.start(root) })
	content, _ := vfs.ReadRegular(filepath.Join(root, "flake.lock"))
	h.session.Update(func(next *Snapshot) []string {
		next.Root = root
		return nil
	})
	h.datasetMu.Lock()
	if !h.selected {
		h.wantChannels(content)
	}
	h.datasetMu.Unlock()
	if _, err := os.Stat(filepath.Join(root, "flake.nix")); err == nil {
		h.options.Snapshot()
	}
}

// datasetsChanged brings the loaded datasets into the session. It reads them
// inside Update, so the last call always installs the newest.
func (h *Handler) datasetsChanged() {
	h.session.Update(func(next *Snapshot) []string {
		next.Options, next.Packages = h.options.Loaded(), h.packages.Loaded()
		next.Flakes = h.fillFlakes(next.Flakes)
		return nil
	})
}

// compute is desired plus the loading of the datasets that it turns out to need.
//
// Asking a store that is still empty starts its load and waits for a copy on this
// machine, never for a download. If there is data then, datasetsChanged marks the
// path, so the session drops this result and runs the path again. A download that
// lands later marks it the same way.
func (h *Handler) compute(ctx context.Context, snap *Snapshot, path string) (Result, error) {
	closed := snap.Open[path] == nil
	h.refreshFlakeFeatures(ctx, snap, path)
	result, err := desired(ctx, h.keeper, &h.files, snap, path)
	if err != nil {
		return result, err
	}
	if closed || snap.Shell == nil {
		h.shell.stop(path)
	} else {
		scripts := result.scripts
		result.then = func() { h.checkShell(path, scripts, snap.Shell) }
	}
	if closed && inWorkspace(snap.Disk, path) {
		h.symbols.names.Put(snap.Disk.Files, path, result.stamp, result.names)
		h.passed.indexed.Add(1)
	}
	result.stamp, result.names = 0, symbols.Signature{} // the session keeps the result
	// A closed file does not load data that only a nested flake uses.
	f, got := snap.flakeOf(path), false
	if f.Options == nil && (!closed || inWorkspace(snap.Disk, path) && (!f.nested || servedBy(h.options, f.want.Options))) {
		got = h.optionsFor(f) != nil
	}
	if f.Packages == nil && result.UsesPackages && (!closed || !f.nested || servedBy(h.packages, f.want.Packages)) {
		got = h.packagesFor(f) != nil || got
	}
	if result.UsesOwn {
		h.askOwn(snap.Own, result.askOwn)
	}
	if result.UsesUnits || !closed && namesUnits(ctx, snap.Open[path]) {
		h.askUnits()
	}
	if got {
		// The store calls this too, but maybe not yet.
		h.datasetsChanged()
	}
	return result, nil
}
