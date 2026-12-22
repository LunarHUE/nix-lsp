package project

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// difference leads from one State to the next.
type difference struct {
	next              *State
	added, removed    []string // of Files, sorted
	newFlake, newLock bool
	flakes            []string // nested ones whose lock came, went or changed
	moved             moves    // where refs may lead elsewhere
}

// rediscover reads the whole workspace that contains start. Any ref may lead
// elsewhere after it. old may be nil.
func rediscover(ctx context.Context, start string, old *State) (*difference, error) {
	next, err := discover(ctx, start)
	if err != nil {
		return nil, err
	}
	if old == nil {
		old = &State{}
	}
	return &difference{
		next:     next,
		added:    missingFrom(old.Files, next.Files),
		removed:  missingFrom(next.Files, old.Files),
		newFlake: old.Root != next.Root || old.HasFlake != next.HasFlake,
		newLock:  !bytes.Equal(old.Lock, next.Lock),
		flakes:   changedFlakes(old.Nested, next.Nested),
		moved:    moves{all: true, came: true},
	}, nil
}

func missingFrom(sorted, files []string) (out []string) {
	for _, path := range files {
		if !contains(sorted, path) {
			out = append(out, path)
		}
	}
	return out
}

// update is rediscover for when only the touched paths changed. It returns nil if
// it cannot tell what that means for the rest of the workspace: when the root
// changed, or a directory or a symlink was touched. It takes a new file in a
// directory without other Nix files for a new directory and reads all of it, and
// drops all of a directory that is gone, because an editor may not report the
// files in either.
func update(ctx context.Context, start string, old *State, touched map[string]bool) *difference {
	if old == nil || old.Root == "" {
		return nil
	}
	if root, err := DetectRoot(start); err != nil || root != old.Root || hasFlake(root) != old.HasFlake {
		return nil
	}
	if real, err := filepath.EvalSymlinks(old.Root); err != nil || real != old.realRoot {
		return nil
	}
	if old.patterns.changed() {
		return nil
	}
	next := *old
	next.Lock = readLock(old.Root)
	u := updater{
		ctx: ctx, old: old,
		moved: moves{near: map[string]bool{}, below: map[string]bool{}, names: map[string]bool{}},
		added: map[string]bool{}, removed: map[string]bool{},
		ignored: map[string]bool{}, gones: map[string]bool{},
	}
	if old.repo.changed(old.realRoot) {
		next.repo = readRepo(ctx, old.realRoot)
		next.repo.share(old.realRoot, old.Root, old.Files)
		if !next.repo.sameRepo(old.repo) {
			return nil
		}
		if !u.staged(old.repo, next.repo) || !u.staged(next.repo, old.repo) || u.mayIgnore(old.repo, next.repo) {
			return nil
		}
	}
	u.ignorer = newIgnorer(ctx, next.repo, old.realRoot)
	defer u.ignorer.close()
	for path := range touched {
		if ctx.Err() != nil || !u.touch(path) {
			return nil
		}
	}
	if u.moved.came {
		u.follow()
	}
	if len(u.added)+len(u.removed) > 0 {
		next.Files = make([]string, 0, len(old.Files)+len(u.added))
		for _, path := range old.Files {
			if !u.removed[path] {
				next.Files = append(next.Files, path)
			}
		}
		for path := range u.added {
			next.Files = append(next.Files, path)
		}
		slices.Sort(next.Files)
		next.flakeDirs = u.flakeDirs()
	}
	next.readNested(old.Nested, touched)
	if u.ignorer != nil && u.ignorer.cmd != nil {
		if u.ignorer.err != nil {
			return nil
		}
		next.patterns = old.patterns.with(u.ignorer.patterns)
	}
	ignored := u.stillIgnored()
	if len(u.links) > 0 || !slices.Equal(ignored, old.ignored) {
		next.setUnsure(slices.Concat(old.links, u.links), ignored)
		u.moved.ignored = missingFrom(ignored, old.ignored)
		u.moved.ignored = append(u.moved.ignored, missingFrom(old.ignored, ignored)...)
		slices.Sort(u.moved.ignored)
	}
	return &difference{
		next:    &next,
		added:   sortedKeys(u.added),
		removed: sortedKeys(u.removed),
		newLock: !bytes.Equal(old.Lock, next.Lock),
		flakes:  changedFlakes(old.Nested, next.Nested),
		moved:   u.moved,
	}
}

// flakeDirs is the flakeDirs of the next State.
func (u *updater) flakeDirs() []string {
	dirs := slices.DeleteFunc(slices.Clone(u.old.flakeDirs), func(dir string) bool {
		return u.removed[filepath.Join(dir, "flake.nix")]
	})
	return append(dirs, u.old.nestedDirs(sortedKeys(u.added))...)
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// updater collects what the touched paths say about the workspace of old.
type updater struct {
	ctx            context.Context
	old            *State
	moved          moves
	added, removed map[string]bool
	links          []string
	ignorer        *ignorer
	ignored        map[string]bool // new ones
	gones          map[string]bool // paths given to gone
}

// mayIgnore reports whether a directory lost its last tracked file, but is still
// there. Git may ignore it now.
func (u *updater) mayIgnore(before, after repo) bool {
	for _, name := range missingFrom(after.tracked, before.tracked) {
		for dir := path.Dir(name); !after.isDir(dir); dir = path.Dir(dir) {
			full := filepath.Join(before.top, filepath.FromSlash(dir))
			if _, inside := u.old.Rel(full); !inside {
				continue
			}
			if _, err := os.Lstat(full); err == nil {
				return true
			}
		}
	}
	return false
}

// stillIgnored returns the ignored directories of the next State, sorted.
func (u *updater) stillIgnored() []string {
	if len(u.ignored)+len(u.gones) == 0 {
		return u.old.ignored
	}
	all := slices.Concat(u.old.ignored, sortedKeys(u.ignored))
	gones := sortedKeys(u.gones)
	all = slices.DeleteFunc(all, func(dir string) bool {
		if !contains(gones, dir) && !isBelow(gones, dir) {
			return false
		}
		_, err := os.Lstat(dir) // it may be back
		return err != nil
	})
	slices.Sort(all)
	return slices.Compact(all)
}

// staged notes the files, and the directories with files, that only one of two
// readings of the index has. It returns false when a submodule is one of them,
// or when one is in a directory that was ignored until now.
func (u *updater) staged(before, after repo) bool {
	note := func(name string) bool {
		path := filepath.Join(u.old.repo.top, filepath.FromSlash(name))
		if rel, ok := u.old.Rel(path); ok {
			path = filepath.Join(u.old.Root, filepath.FromSlash(rel))
		}
		u.moved.note(path)
		u.moved.came = true
		return !u.old.inIgnored(path)
	}
	if !slices.Equal(before.submodules, after.submodules) {
		return false
	}
	old := before.tracked
	for _, name := range after.tracked {
		for len(old) > 0 && old[0] < name {
			old = old[1:]
		}
		if len(old) > 0 && old[0] == name {
			continue
		}
		if !note(name) {
			return false
		}
		for dir := path.Dir(name); !before.isDir(dir); dir = path.Dir(dir) {
			note(dir)
		}
	}
	return true
}

// touch looks at one path. It returns false when only reading the whole workspace
// can tell what changed.
func (u *updater) touch(path string) bool {
	if path == u.old.repo.index {
		return true
	}
	rel, ok := u.old.Rel(path)
	if !ok || rel == "." {
		u.moved.add(path, path) // for the refs that lead out of the workspace
		u.moved.came = true
		return !ok
	}
	at, skipped, regular := u.old.Root, false, false
	names := strings.Split(rel, "/")
	for i, name := range names {
		at = filepath.Join(at, name)
		if contains(u.old.links, at) || name == ".git" || name == ".gitignore" {
			return false
		}
		info, err := os.Lstat(at)
		isLast := i == len(names)-1
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			u.gone(at)
			return true
		case err != nil, info.Mode()&os.ModeSymlink != 0, info.IsDir() == isLast:
			return false
		}
		regular = info.Mode().IsRegular()
		skipped = skipped || !isLast && (shouldSkipDir(name) || isWorktree(at) || u.ignored[at] || contains(u.old.ignored, at))
	}
	switch {
	case skipped || filepath.Ext(at) != ".nix" || !regular:
		u.moved.add(at, at)
		u.moved.came = true
		return !u.old.hasFile(at)
	case u.old.hasFile(at) || u.added[at]:
		u.moved.add(at, at) // it may have been gone for a moment
		return true
	case len(filesBelow(u.old.Files, at)) > 0:
		return false // it was a directory
	}
	return u.created(at)
}

// gone notes that nothing is at path any more, which was a file or a directory.
func (u *updater) gone(path string) {
	if u.moved.below[fold(path)] {
		return
	}
	u.moved.add(path, path)
	u.moved.came = true
	u.gones[path] = true
	if u.old.hasFile(path) {
		u.removed[path] = true
	}
	for _, file := range filesBelow(u.old.Files, path) {
		u.removed[file] = true
	}
}

// created notes a new file.
func (u *updater) created(path string) bool {
	top := path
	for dir := filepath.Dir(path); dir != u.old.Root && len(filesBelow(u.old.Files, dir)) == 0; dir = filepath.Dir(dir) {
		top = dir
	}
	u.moved.add(path, top)
	u.moved.came = true
	if top == path {
		u.added[path] = true
		return true
	}
	rel, ok := u.old.Rel(top)
	if !ok {
		return false
	}
	at, real := u.old.Root, u.old.realRoot
	for name := range strings.SplitSeq(rel, "/") {
		at, real = filepath.Join(at, name), filepath.Join(real, name)
		if u.ignorer.ignored(real) {
			u.ignored[at] = true
			return true
		}
	}
	found, err := crawl(u.ctx, top, real, u.ignorer)
	if err != nil {
		return false
	}
	for _, file := range found.files {
		u.added[file] = true
	}
	for _, dir := range found.ignored {
		u.ignored[dir] = true
	}
	u.links = append(u.links, found.links...)
	return true
}

// follow looks again at the symlinks to files, because what they lead to may have
// come or gone.
func (u *updater) follow() {
	for _, link := range u.old.links {
		if filepath.Ext(link) != ".nix" || u.removed[link] {
			continue
		}
		info, err := os.Stat(link)
		isFile := err == nil && info.Mode().IsRegular()
		if isFile == u.old.hasFile(link) {
			continue
		}
		u.moved.add(link, link)
		if isFile {
			u.added[link] = true
		} else {
			u.removed[link] = true
		}
	}
}

// filesBelow returns the part of sorted that is in dir or deeper.
func filesBelow(sorted []string, dir string) []string {
	prefix := dir + string(filepath.Separator)
	from, _ := slices.BinarySearch(sorted, prefix)
	to := from
	for to < len(sorted) && strings.HasPrefix(sorted[to], prefix) {
		to++
	}
	return sorted[from:to]
}

// moves says which refs may lead elsewhere. The paths in it are folded, because
// some file systems ignore case.
type moves struct {
	all   bool
	came  bool            // something came or went; otherwise files were only written
	near  map[string]bool // paths that changed themselves
	below map[string]bool // paths that came or went with everything in them
	names map[string]bool // the last elements of all these
	// ignored lists the directories that became ignored or no longer are, spelled
	// like the workspace and sorted. A file there may lack a git answer, or need one.
	ignored []string
}

func fold(path string) string { return strings.ToLower(path) }

// add notes that path changed, and all of top, which is path or a directory above.
func (m *moves) add(path, top string) {
	m.below[fold(top)] = true
	m.names[fold(filepath.Base(top))] = true
	m.note(path)
}

// note notes that path changed, but nothing below it.
func (m *moves) note(path string) {
	path = fold(path)
	paths := []string{path, strings.TrimSuffix(path, ".in")} // the file a template makes
	if dir, name := filepath.Split(path); name == "default.nix" {
		paths = append(paths, filepath.Clean(dir)) // leads to its default.nix
	}
	for _, path := range paths {
		m.near[path] = true
		m.names[filepath.Base(path)] = true
	}
}

// leads returns which refs of source, a file of state, may lead elsewhere, by their
// place in r. Those that go through a symlink or leave the workspace always may.
func (m *moves) leads(state *State, source string, r record) (out []int) {
	all := m.all || r.base != "" || contains(state.links, source) || len(m.ignored) > 0 && isBelow(m.ignored, source)
	depth := 0
	if !all {
		depth = strings.Count(source[len(state.Root):], string(filepath.Separator)) - 1
	}
	for i, ref := range r.refs {
		if all || m.mayName(state, ref.literal, depth) && m.moves(state, filepath.Join(filepath.Dir(source), filepath.FromSlash(ref.literal))) {
			out = append(out, i)
		}
	}
	return out
}

// mayName is a cheap test that rules out most refs. A literal in a file depth
// directories below the root leads to a moved path, through a symlink or into an
// ignored directory, only if it has the name of one in it or ends in "..".
func (m *moves) mayName(state *State, literal string, depth int) bool {
	last := ".."
	for name := range strings.SplitSeq(literal, "/") {
		switch name {
		case "", ".":
			continue
		case "..":
			if depth--; depth < 0 {
				return true
			}
		default:
			if m.names[fold(name)] || shouldSkipDir(name) || state.unsure[name] {
				return true
			}
		}
		last = name
	}
	return last == ".."
}

// moves reports whether a ref to target may lead elsewhere.
func (m *moves) moves(state *State, target string) bool {
	if !state.plain(target) {
		return true
	}
	root := fold(state.Root)
	target = fold(target)
	if m.near[target] {
		return true
	}
	for ; len(target) > len(root); target = filepath.Dir(target) {
		if m.below[target] {
			return true
		}
	}
	return false
}

// plain reports whether path is in the workspace and neither goes through a
// symlink that is known there nor into a directory that is not read.
func (s *State) plain(path string) bool {
	rel, ok := strings.CutPrefix(path, s.Root)
	if !ok || rel != "" && !os.IsPathSeparator(rel[0]) {
		return false
	}
	for at := path; len(at) > len(s.Root); at = filepath.Dir(at) {
		if shouldSkipDir(filepath.Base(at)) || len(s.links) > 0 && contains(s.links, at) || len(s.ignored) > 0 && contains(s.ignored, at) {
			return false
		}
	}
	return true
}
