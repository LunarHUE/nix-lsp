package server

import (
	"context"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

// flakeof.go answers which flake a file is in and what nixpkgs data it has. A
// repository can hold several flakes, each on its own release, so nothing else may
// read the root's lock or the root's data for a file.
//
// Snapshot.flakeOf has the data that is loaded, for diagnostics. Handler.optionsFor
// and packagesFor load it when it is not, for requests.
//
// The root's data is in Handler.options and Handler.packages for as long as the
// server runs. The data of a nested flake on another release is in a pool, which
// drops it some minutes after the last file that uses it closes. So the warnings of
// closed files that need the data come and go with it: they show while a file of the
// flake is open, and closed files never load it.

// flakeData is a flake and its nixpkgs data. It is immutable.
type flakeData struct {
	project.Flake
	Releases renamed.Releases
	Options  *dataset.Snapshot[*options.Index]  // nil until loaded
	Packages *dataset.Snapshot[*packages.Index] // nil until loaded

	nested bool
	want   flake.Channels // of a nested one
}

// flakeOf returns the flake that the file at path is in: the nearest one that has a
// lock, else the root's.
func (s *Snapshot) flakeOf(path string) *flakeData {
	root := &flakeData{Flake: project.Flake{Dir: "."}, Releases: s.Releases, Options: s.Options, Packages: s.Packages}
	if s.Disk == nil {
		if s.Root != "" && project.InNestedFlake(s.Root, path) {
			// Nobody has read its lock yet, and the root's data may be wrong for it.
			return &flakeData{nested: true}
		}
		return root
	}
	root.Flake = s.Disk.FlakeOf(path)
	for _, f := range s.Flakes {
		if f.Dir == root.Dir {
			return f
		}
	}
	return root
}

// optionsFor returns the options data of f. It loads them if they are not, and waits
// for a copy on this machine but not for a download.
func (h *Handler) optionsFor(f *flakeData) *dataset.Snapshot[*options.Index] {
	return ask(h.options, h.nestedOptions, f, f.want.Options, f.Options)
}

// packagesFor is optionsFor for the packages.
func (h *Handler) packagesFor(f *flakeData) *dataset.Snapshot[*packages.Index] {
	return ask(h.packages, h.nestedPackages, f, f.want.Packages, f.Packages)
}

// packagesWait is packagesFor for the file at path, but it also waits for a download
// until ctx ends. The error says why there is no data. Both are nil when the user
// turned the packages off. The ID names the data that is wanted.
func (h *Handler) packagesWait(ctx context.Context, path string, f *flakeData) (*dataset.Snapshot[*packages.Index], dataset.ID, error) {
	if f.nested && f.want.Packages.Channel == "" {
		// Its lock is read when the files are listed.
		if err := h.keeper.WaitIdle(ctx); err != nil {
			return nil, dataset.ID{}, err
		}
		f = h.session.Snapshot().flakeOf(path)
	}
	if data := h.packagesFor(f); data != nil {
		return data, data.ID, nil
	}
	id := h.packages.Wanted()
	var err error
	if f.nested && !servedBy(h.packages, f.want.Packages) {
		id = f.want.Packages
		_, err = h.nestedPackages.Wait(ctx, id.Channel)
	} else {
		_, err = h.packages.Wait(ctx)
	}
	if err != nil {
		return nil, id, err
	}
	return h.packagesFor(f), id, nil
}

func ask[T dataset.Index](root *dataset.Store[T], pool *dataset.Pool[T], f *flakeData, id dataset.ID, loaded *dataset.Snapshot[T]) *dataset.Snapshot[T] {
	switch {
	case !f.nested:
		return root.Snapshot()
	case id.Channel == "":
		return nil // see flakeOf
	case servedBy(root, id):
		return as(id, root.Snapshot(), loaded)
	}
	return as(id, pool.Snapshot(id.Channel), loaded)
}

// servedBy reports whether the root's data is right for id: it is of the same
// channel, or a file that the user chose for the whole workspace, or off.
func servedBy[T dataset.Index](root *dataset.Store[T], id dataset.ID) bool {
	channel := root.Wanted().Channel
	return channel == "" || channel == id.Channel
}

// loadedFor is ask without loading.
func loadedFor[T dataset.Index](root *dataset.Store[T], pool *dataset.Pool[T], id dataset.ID, before *dataset.Snapshot[T]) *dataset.Snapshot[T] {
	if servedBy(root, id) {
		return as(id, root.Loaded(), before)
	}
	return as(id, pool.Loaded(id.Channel), before)
}

// as returns data for a flake that wants id. Two flakes on one channel share the
// index, but the data can be exact for one of them only. The result is before if that
// says the same, so that a comparison finds no change.
func as[T dataset.Index](id dataset.ID, data, before *dataset.Snapshot[T]) *dataset.Snapshot[T] {
	if data == nil || data.ID.Channel == "" || data.ID == id {
		return data
	}
	if before != nil && before.ID == id && any(before.Index) == any(data.Index) {
		return before
	}
	return &dataset.Snapshot[T]{ID: id, Index: data.Index}
}

// nestedFlakes returns the entries of Snapshot.Flakes for state, without data. It
// returns before when nothing they depend on changed.
func nestedFlakes(state, old *project.State, before []*flakeData) []*flakeData {
	if len(state.Nested) == 0 {
		return nil
	}
	if old != nil && string(old.Lock) == string(state.Lock) && slices.EqualFunc(old.Nested, state.Nested, project.Flake.Equal) {
		return before
	}
	locks := make([]*flake.Lock, 1, len(state.Nested)+1)
	locks[0] = readLock(state.Lock)
	for _, f := range state.Nested {
		locks = append(locks, readLock(f.Lock))
	}
	wants := flake.ShareChannels(locks)[1:]
	out := make([]*flakeData, len(wants))
	for i, f := range state.Nested {
		out[i] = &flakeData{Flake: f, Releases: renamed.ReleasesOf(locks[i+1]), nested: true, want: wants[i]}
	}
	return out
}

// readLock parses a flake.lock. A missing or unreadable one is nil.
func readLock(content []byte) *flake.Lock {
	lock, err := flake.ParseLock(content)
	if err != nil {
		return nil
	}
	return lock
}

// fillFlakes puts the loaded data into flakes, and returns flakes itself when that
// changes nothing.
func (h *Handler) fillFlakes(flakes []*flakeData) []*flakeData {
	out := flakes
	for i, f := range flakes {
		filled := *f
		filled.Options = loadedFor(h.options, h.nestedOptions, f.want.Options, f.Options)
		filled.Packages = loadedFor(h.packages, h.nestedPackages, f.want.Packages, f.Packages)
		if filled.Options == f.Options && filled.Packages == f.Packages {
			continue
		}
		if &out[0] == &flakes[0] {
			out = slices.Clone(flakes)
		}
		out[i] = &filled
	}
	return out
}

// openFlakes calls use with each nested flake that has an open file.
func (h *Handler) openFlakes(use func(*flakeData)) {
	snap := h.session.Snapshot()
	if len(snap.Flakes) == 0 {
		return
	}
	for path := range snap.Open {
		if f := snap.flakeOf(path); f.nested {
			use(f)
		}
	}
}

// changedFor calls all for the directory of every nested flake whose options, lock or
// releases differ between two snapshots, and some where only the packages do.
func changedFor(prev, next []*flakeData, all, some func(dir string)) {
	if len(prev) == len(next) && (len(prev) == 0 || &prev[0] == &next[0]) {
		return
	}
	old := make(map[string]*flakeData, len(prev))
	for _, f := range prev {
		old[f.Dir] = f
	}
	for _, f := range next {
		was := old[f.Dir]
		delete(old, f.Dir)
		switch {
		case was == nil || was.Options != f.Options || was.Releases != f.Releases || was.want != f.want:
			all(f.Dir)
		case was.Packages != f.Packages:
			some(f.Dir)
		}
	}
	for dir := range old {
		all(dir)
	}
}

// inputPackagesWait returns the packages of an input of f, and waits for them until ctx
// ends. They are nil if the lock names no channel or there is no data.
func (h *Handler) inputPackagesWait(ctx context.Context, f *flakeData, input string) *dataset.Snapshot[*packages.Index] {
	id, ok := inputPackages(f.Flake, input)
	if !ok {
		return nil
	}
	switch h.packages.Wanted().Channel {
	case "":
		return nil // off, or a file that the user chose for the project
	case id.Channel:
		data, _ := h.packages.Wait(ctx)
		return as(id, data, nil)
	}
	data, _ := h.nestedPackages.Wait(ctx, id.Channel)
	return as(id, data, nil)
}

// packagesOf returns the packages to offer for an input of the flake around path, without
// waiting. If those of the input are not there, they are the project's, and then sure is
// false, since the versions can differ.
func (h *Handler) packagesOf(path, input string) (data *dataset.Snapshot[*packages.Index], sure bool) {
	f := h.session.Snapshot().flakeOf(path)
	if input == "" {
		return h.packagesFor(f), true
	}
	if id, ok := inputPackages(f.Flake, input); ok {
		switch h.packages.Wanted().Channel {
		case "":
		case id.Channel:
			data = h.packages.Snapshot()
		default:
			data = h.nestedPackages.Snapshot(id.Channel)
		}
		if data != nil {
			return data, true
		}
	}
	return h.packagesFor(f), false
}
