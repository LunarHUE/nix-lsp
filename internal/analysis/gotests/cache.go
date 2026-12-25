package gotests

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	// maxFile is the longest test file to read.
	maxFile = 4 << 20
	// maxFiles and maxDirs bound what one question looks at.
	maxFiles = 30000
	maxDirs  = 60000
	// maxKept bounds the names in a Cache.
	maxKept = 500000
)

// Cache keeps which tests the files of a workspace have. It is safe for concurrent use.
type Cache struct {
	mu    sync.Mutex
	dirs  map[string]dirEntry
	files map[string]fileEntry
	kept  int // names in files
	// last has a file for each name that Check found there. The next check of the same
	// text looks there first.
	last map[string]string

	// walking is held by the one that looks at a whole workspace, so that the others find
	// everything read.
	walking chan struct{}
}

// NewCache returns an empty Cache.
func NewCache() *Cache {
	return &Cache{dirs: map[string]dirEntry{}, files: map[string]fileEntry{}, last: map[string]string{}, walking: make(chan struct{}, 1)}
}

// dirEntry is what a directory holds. The names are sorted.
type dirEntry struct {
	stamp       string
	files, dirs []string // the test files and the directories
	hasGit      bool     // it has an entry .git
	unsure      bool     // it cannot be read
	empty       bool
}

type fileEntry struct {
	stamp  string
	funcs  []Func
	unsure bool // it cannot be read, or not all of it
}

func (c *Cache) dir(path string) dirEntry {
	stamp := project.FileStamp(path)
	c.mu.Lock()
	entry, known := c.dirs[path]
	c.mu.Unlock()
	if known && stamp != "" && entry.stamp == stamp {
		return entry
	}
	entry = dirEntry{stamp: stamp}
	entries, err := os.ReadDir(path)
	entry.unsure, entry.empty = err != nil, len(entries) == 0
	for _, e := range entries {
		switch name := e.Name(); {
		case name == ".git":
			entry.hasGit = true
		case name == ".gitignore":
			// Tests that git ignores are written by some command, perhaps not yet.
			content, err := readFile(filepath.Join(path, name))
			entry.unsure = entry.unsure || err != nil || bytes.Contains(content, []byte("_test.go"))
		case e.IsDir():
			entry.dirs = append(entry.dirs, name)
		case !strings.HasSuffix(name, "_test.go"):
		case e.Type().IsRegular():
			entry.files = append(entry.files, name)
		default:
			entry.unsure = true // a link may lead out of the workspace
		}
	}
	if stamp != "" {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.dirs) >= maxDirs {
			clear(c.dirs)
		}
		c.dirs[path] = entry
	}
	return entry
}

func (c *Cache) file(path string) fileEntry {
	stamp := project.FileStamp(path)
	c.mu.Lock()
	entry, known := c.files[path]
	c.mu.Unlock()
	if known && stamp != "" && entry.stamp == stamp {
		return entry
	}
	entry = fileEntry{stamp: stamp, unsure: true}
	if content, err := readFile(path); err == nil {
		funcs, whole := scan(content)
		entry.funcs, entry.unsure = slices.Clip(funcs), !whole
	}
	if stamp != "" {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.kept+len(entry.funcs) > maxKept || len(c.files) >= maxFiles {
			clear(c.files)
			c.kept = 0
		}
		c.kept += len(entry.funcs) - len(c.files[path].funcs)
		c.files[path] = entry
	}
	return entry
}

// remember keeps where the names are.
func (c *Cache) remember(known map[string][]place) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.last) > maxNames {
		clear(c.last)
	}
	for name, places := range known {
		c.last[name] = places[0].path
	}
}

// stillThere returns the stamps of the files below root that have the wanted names, if
// each is where it was at the last check.
func (c *Cache) stillThere(root string, wanted map[string]bool) (stamps map[string]string, ok bool) {
	stamps = map[string]string{}
	for name := range wanted {
		c.mu.Lock()
		path := c.last[name]
		c.mu.Unlock()
		if !(folder{root, true}).holds(path) {
			return nil, false
		}
		file := c.file(path)
		if !slices.ContainsFunc(file.funcs, func(f Func) bool { return f.Name == name }) {
			return nil, false
		}
		stamps[path] = file.stamp
	}
	return stamps, true
}

func readFile(path string) ([]byte, error) {
	content, err := vfs.ReadRegularAfter(path, func(size int64) error {
		if size > maxFile {
			return errors.New("too long")
		}
		return nil
	})
	if err == nil && len(content) > maxFile {
		err = errors.New("too long")
	}
	return content, err
}

// folder is a directory, or with below also everything in it.
type folder struct {
	dir   string
	below bool
}

// place is where a function is.
type place struct {
	path string
	Func
}

// view is the workspace as one question sees it. It looks at each file once.
type view struct {
	cache *Cache
	state *project.State
	dirs  map[string]dirEntry
	files map[string]fileEntry
	// unsure reports that something was left out, so that a name without a function may
	// have one.
	unsure bool
	whole  bool // all was seen
}

func (c *Cache) look(state *project.State) *view {
	return &view{cache: c, state: state, dirs: map[string]dirEntry{}, files: map[string]fileEntry{}}
}

// visit looks at the files in t.
func (v *view) visit(ctx context.Context, t folder) error {
	for queue := []string{t.dir}; len(queue) > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		entry, seen := v.dirs[dir]
		if !seen {
			if len(v.dirs) >= maxDirs || len(v.files) >= maxFiles {
				v.unsure = true
				return nil
			}
			if entry = v.cache.dir(dir); dir != v.state.Root && v.state.LeavesOut(dir, entry.hasGit) {
				entry = dirEntry{stamp: entry.stamp}
			}
			// Git cannot track an empty directory, but it makes one for a submodule that
			// is not there yet.
			if entry.empty && len(entry.dirs) == 0 && fileExists(filepath.Join(v.state.Root, ".gitmodules")) {
				v.unsure = true
			}
			v.dirs[dir] = entry
			v.unsure = v.unsure || entry.unsure
			for _, name := range entry.files {
				path := filepath.Join(dir, name)
				file := v.cache.file(path)
				v.files[path] = file
				v.unsure = v.unsure || file.unsure
			}
		}
		if t.below {
			for _, name := range entry.dirs {
				queue = append(queue, filepath.Join(dir, name))
			}
		}
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// visitAll looks at the whole workspace.
func (v *view) visitAll(ctx context.Context) error {
	if v.whole {
		return nil
	}
	select {
	case v.cache.walking <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-v.cache.walking }()
	if err := v.visit(ctx, folder{v.state.Root, true}); err != nil {
		return err
	}
	v.whole = true
	return nil
}

// places returns the functions with one of the names that are in the folders, or in all that
// was seen if folders is nil.
func (v *view) places(wanted map[string]bool, folders []folder) map[string][]place {
	found := map[string][]place{}
	for path, file := range v.files {
		if folders != nil && !slices.ContainsFunc(folders, func(t folder) bool { return t.holds(path) }) {
			continue
		}
		for _, f := range file.funcs {
			if wanted[f.Name] {
				found[f.Name] = append(found[f.Name], place{path, f})
			}
		}
	}
	return found
}

func (t folder) holds(path string) bool {
	return filepath.Dir(path) == t.dir || t.below && strings.HasPrefix(path, strings.TrimSuffix(t.dir, string(filepath.Separator))+string(filepath.Separator))
}

// Place is a test in a file.
type Place struct {
	Path string
	// Range is that of the name.
	Range syntax.Range
	// Text is the comment above the function, and its first line.
	Text string
}

// locate reads the files again, since they can change at any time.
func locate(name string, found []place) (places []Place) {
	files := map[string]bool{}
	for _, p := range found {
		if files[p.path] {
			continue
		}
		files[p.path] = true
		content, err := readFile(p.path)
		if err != nil {
			continue
		}
		funcs, _ := scan(content)
		index := textpos.NewIndex(content)
		for _, f := range funcs {
			if f.Name == name && !f.Method {
				places = append(places, Place{p.path, syntax.Range(index.RangeAt(f.Offset, f.Offset+len(name))), describe(content, f.Offset)})
			}
		}
	}
	slices.SortFunc(places, func(a, b Place) int { return strings.Compare(a.Path, b.Path) })
	return places
}
