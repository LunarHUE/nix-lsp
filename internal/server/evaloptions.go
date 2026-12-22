package server

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
)

// evaluatedSpec describes the evaluated option list, which has the options of the
// user's own modules and of every input. Its store is like the downloaded one's,
// with the key of the files that declare options in place of the channel.
var evaluatedSpec = dataset.Spec[*options.Index]{
	Kind: "evaluated-options", Version: options.FormatVersion, Min: 1, MaxBytes: 256 << 20,
	// The key names the content, so a list never gets old. fetchOptions may wait
	// for the user, and the engine has a timeout of its own.
	TTL: 365 * 24 * time.Hour, Timeout: 30 * 24 * time.Hour,
	Decode: options.Parse, Restore: options.Open,
}

// keptOptionLists is how many lists stay on disk, over all workspaces.
const keptOptionLists = 8

func (ev *evaluation) optionStore() *dataset.Store[*options.Index] {
	return dataset.New(evaluatedSpec, ev.fetchOptions, ev.cache, returnMemory)
}

// fetchOptions evaluates the option list that key names. After a failure it tries
// again when the files have changed, not before.
func (ev *evaluation) fetchOptions(ctx context.Context, key, _ string) (io.ReadCloser, error) {
	for {
		ev.mu.Lock()
		host, changed := ev.host, ev.changed
		ev.mu.Unlock()
		// With another key the store is about to stop this.
		if ev.engine.OptionsKey(ctx, host) == key {
			list, err := ev.optionList(ctx, host)
			if err == nil {
				ev.dropOldLists()
				return list, nil
			}
			var failure *eval.Error
			if ctx.Err() == nil && !errors.As(err, &failure) {
				ev.tell(err)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		}
	}
}

// optionList returns the list once all of it is there. It goes through a file, as
// it is some 20 MB of text.
func (ev *evaluation) optionList(ctx context.Context, host eval.Host) (io.ReadCloser, error) {
	list, err := ev.engine.OptionList(ctx, host)
	if err != nil {
		return nil, err
	}
	defer list.Close()
	file, err := os.CreateTemp("", "nixls-options-*")
	if err != nil {
		return nil, err
	}
	spool := spoolFile{file}
	if _, err = io.Copy(file, list); err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		spool.Close()
		return nil, err
	}
	return spool, nil
}

// spoolFile is a temporary file that is gone after Close.
type spoolFile struct{ *os.File }

func (f spoolFile) Close() error {
	return errors.Join(f.File.Close(), os.Remove(f.Name()))
}

func (ev *evaluation) dropOldLists() {
	names, _ := filepath.Glob(filepath.Join(ev.cache, evaluatedSpec.Kind, "*.cache"))
	age := func(name string) time.Time {
		if info, err := os.Stat(name); err == nil {
			return info.ModTime()
		}
		return time.Time{}
	}
	slices.SortFunc(names, func(a, b string) int { return age(b).Compare(age(a)) })
	// One more is about to be written.
	for _, name := range names[min(len(names), keptOptionLists-1):] {
		os.Remove(name)
	}
}

// evaluatedOptions returns the evaluated options, the previous ones while newer
// ones are being made, or nil.
func (h *Handler) evaluatedOptions() *options.Index {
	ev := h.evalNow()
	if ev == nil {
		return nil
	}
	ev.mu.Lock()
	store := ev.options
	ev.mu.Unlock()
	if store == nil {
		return nil
	}
	now := store.Snapshot()
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if now != nil {
		ev.lastOptions = now
	}
	if ev.lastOptions == nil {
		return nil
	}
	return ev.lastOptions.Index
}

// optionView is a set of options as one file sees it.
type optionView struct {
	index *options.Index
	// prefix comes before the paths written in the file.
	prefix  []string
	channel string // links declarations to nixpkgs
	// home says that the index has the options of the workspace, for paths below
	// homePrefix. Those that a home-manager module declares are at the top of it.
	home bool
}

// homePrefix is where a system configuration has the options of home-manager.
var homePrefix = []string{"home-manager", "users", "<name>"}

// optionViews lists where to look up the options written in the file, best first:
// the evaluated ones, for a system and for home-manager, then the downloaded ones and
// those that the workspace declares.
func (h *Handler) optionViews(path string) []optionView {
	var views []optionView
	if index := h.evaluatedOptions(); index != nil {
		views = []optionView{{index: index}, {index: index, prefix: homePrefix}}
		if h.evalNow().isHome(path) {
			slices.Reverse(views)
		}
	}
	if data := h.optionsFor(h.session.Snapshot().flakeOf(path)); data != nil {
		for i := range views {
			views[i].channel = data.ID.Channel
		}
		views = append(views, optionView{index: data.Index, channel: data.ID.Channel})
	}
	if index := h.ownOptionsNow(); index != nil {
		views = append(views, optionView{index: index}, optionView{index: index, home: true})
	}
	return views
}

// optionViewsIn is optionViews for the paths in one module of the file. Under is where
// the module's own options are, if it is a submodule.
func (h *Handler) optionViewsIn(path string, m scopes.OptionModule) (views []optionView, under []string) {
	views, under = h.optionViews(path), h.own.under(path, m)
	for i := range views {
		views[i].prefix = slices.Concat(views[i].prefix, under)
	}
	if under != nil {
		views = slices.DeleteFunc(views, func(v optionView) bool { return v.home })
	}
	return views, under
}

// isHome guesses whether a file is a home-manager module, from what an evaluation
// said about it or from its name.
func (ev *evaluation) isHome(path string) bool {
	if ev == nil {
		return false
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	rel, err := filepath.Rel(ev.root, path)
	return ev.homeFiles[path] || err == nil && strings.Contains(strings.ToLower(rel), "home")
}

// path returns where the index has an option that a file writes as path.
func (v optionView) path(path []string) []string {
	if !v.home {
		return slices.Concat(v.prefix, path)
	}
	n := len(homePrefix)
	if len(path) >= n && slices.Equal(path[:n-1], homePrefix[:n-1]) && inHome(v.index, path[n:]) {
		return path[n:]
	}
	return []string{""} // no option has this name
}

// inHome reports whether a home-manager module declares an option at path, above it or
// below it.
func inHome(index *options.Index, path []string) bool {
	if doc, _, ok := index.LookupNearest(path); ok {
		return slices.ContainsFunc(doc.Declarations, homeFile)
	}
	budget := 1000
	var below func(path []string) bool
	below = func(path []string) bool {
		for _, child := range index.Children(path) {
			if budget--; budget < 0 {
				return false
			}
			at := append(slices.Clip(path), child.Name)
			if !child.IsOption {
				if below(at) {
					return true
				}
			} else if doc, ok := index.Lookup(at); ok && slices.ContainsFunc(doc.Declarations, homeFile) {
				return true
			}
		}
		return false
	}
	return below(path)
}

// homeFile guesses from its path whether a file is a home-manager module. It takes only
// names that say so, and no path that also names another system.
func homeFile(path string) bool {
	home := false
	for _, name := range strings.Split(strings.TrimSuffix(strings.ToLower(path), ".nix"), "/") {
		switch strings.ReplaceAll(name, "-", "") {
		case "home", "homes", "hm", "homemanager", "homemodules", "homemanagermodules":
			home = true
		case "nixos", "nixosmodules", "darwin", "nixdarwin", "darwinmodules":
			return false
		}
	}
	return home
}

// markdown describes the option nearest to path, and says how many names of path
// it has.
func (v optionView) markdown(path []string) (string, int) {
	doc, matched, ok := v.index.LookupNearest(v.path(path))
	if !ok || len(matched) <= len(v.prefix) {
		return "", 0
	}
	channel := v.channel
	// Only nixpkgs' own files are on the channel.
	if slices.ContainsFunc(doc.Declarations, func(file string) bool { return !strings.HasPrefix(file, "nixos/") }) {
		channel = ""
	}
	matched = matched[len(v.prefix):]
	if v.home {
		matched = path[:len(homePrefix)+len(matched)]
	}
	return doc.MarkdownForChannel(matched, channel), len(matched)
}

// optionMarkdown describes the option at path in the best of the views, and says how many
// names of path it has. The text is "" for a path that no list knows.
func optionMarkdown(views []optionView, path []string) (string, int) {
	best, text := 0, ""
	for _, view := range views {
		if found, n := view.markdown(path); n > best {
			best, text = n, found
		}
	}
	return text, best
}

// optionChildren lists the options below prefix whose name starts with partial. It
// also returns the full path of prefix, which completionItem/resolve looks up. The
// first list that has any wins. The options of the workspace join in, as they can be
// in a group that nixpkgs has too.
func (h *Handler) optionChildren(views []optionView, prefix []string, partial string) ([]options.Child, []string) {
	var found []options.Child
	var at []string
	own := h.own.index.Load()
	for _, view := range views {
		if len(found) > 0 && (view.index != own || !slices.Equal(at, view.path(prefix))) {
			continue
		}
		known := map[string]bool{}
		for _, child := range found {
			known[child.Name] = true
		}
		full := view.path(prefix)
		for _, child := range view.index.Children(full) {
			if strings.HasPrefix(child.Name, partial) && !known[child.Name] &&
				(!view.home || inHome(view.index, append(slices.Clip(full), child.Name))) {
				found, at = append(found, child), full
			}
		}
	}
	return found, at
}

// optionType returns the type of the option at exactly path.
func optionType(views []optionView, path []string) string {
	for _, view := range views {
		if typ, ok := view.index.Type(view.path(path)); ok {
			return typ
		}
	}
	return ""
}
