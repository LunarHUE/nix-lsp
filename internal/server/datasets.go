package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

const (
	// datasetTTL is how long a cached dataset is served before the next download.
	datasetTTL = 7 * 24 * time.Hour
	// datasetTimeout bounds one download attempt. It leaves room for the roughly
	// 10 MB packages body on a slow line.
	datasetTimeout = 5 * time.Minute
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
	}
	h.openDatasets(dataset.Channels(http.DefaultClient), dir)
}

// openDatasets creates the stores. A nil fetch turns downloads off.
func (h *Handler) openDatasets(fetch dataset.Fetcher, dir string) {
	h.download = fetch != nil
	h.options = dataset.New(optionsSpec, fetch, dir, h.refreshOpenDiagnostics)
	h.packages = dataset.New(packagesSpec, fetch, dir, h.refreshOpenDiagnostics)
}

// configureDatasets applies the client's settings. It runs before workspace
// discovery, whose result picks the channel for the datasets the client did not
// set. Nothing loads until a request needs it.
func (h *Handler) configureDatasets(params json.RawMessage) {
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

// selectChannels points the downloaded datasets at the channel the current flake
// lock names. The mutex keeps a slower caller from applying an older lock last.
func (h *Handler) selectChannels() {
	h.datasetMu.Lock()
	defer h.datasetMu.Unlock()
	lock, _, err := facts.FlakeLock(h.bgCtx, h.memo)
	if err != nil {
		return // the handler is closing
	}
	channels := flake.NixpkgsChannels(lock)
	if h.autoOptions {
		h.options.Want(channels.Options)
	}
	if h.autoPackages {
		h.packages.Want(channels.Packages)
	}
}
