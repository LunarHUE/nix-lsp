package project

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/lockfile"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// locks.go finds out which lock files changed since the last commit, for the hashes that
// follow from them. That takes git, so it happens in a goroutine of its own. Callers get
// what is known, and a Change names their file when that turns out to be different.

const (
	// maxLock is the longest lock file or Nix file to read from git. The largest
	// package-lock.json files have some megabytes.
	maxLock = 32 << 20
	// maxCompared bounds how many comparisons a Keeper remembers.
	maxCompared = 256
)

// LockUse is a hash in a Nix file that follows from a lock file.
type LockUse struct {
	Attr     string // which hash, as lockfile.For wants it
	Src, Sub string // as in fetchers.LockedHash
}

// LockChange is what the Keeper knows about the lock file of a LockUse.
type LockChange struct {
	// File is the lock file that differs from the last commit, "" for none. It is
	// relative to the repository, or just a name when it is next to the Nix file.
	File string
	// Nix is the content of the Nix file in the last commit.
	Nix string
}

// lockRecord is immutable.
type lockRecord struct {
	uses  []LockUse
	found []LockChange // one for each use, or nil when nothing changed or is known yet
	// print names all that found follows from. "" means to look again.
	print string
}

// TrackLocks returns what is known about the lock files of source, one LockChange for each
// use or none at all. When that changes, a Change lists source as affected. It never
// waits for git.
func (k *Keeper) TrackLocks(source string, uses []LockUse) []LockChange {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(uses) == 0 {
		delete(k.locks, source)
		return nil
	}
	if r := k.locks[source]; r != nil && slices.Equal(r.uses, uses) {
		return r.found
	}
	k.locks[source] = &lockRecord{uses: slices.Clone(uses)}
	k.checkLocksLocked()
	return nil
}

// LockChanges returns the last answer of TrackLocks for the same uses.
func (k *Keeper) LockChanges(source string, uses []LockUse) []LockChange {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r := k.locks[source]; r != nil && slices.Equal(r.uses, uses) {
		return r.found
	}
	return nil
}

// CheckLocks looks again at the lock files and commits that the tracked hashes follow
// from. It returns at once. Poll does this too.
func (k *Keeper) CheckLocks() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.checkLocksLocked()
}

func (k *Keeper) checkLocksLocked() {
	if len(k.locks) == 0 || k.ctx.Err() != nil {
		return
	}
	k.locksDirty = true
	if k.locksIdle == nil {
		k.locksIdle = make(chan struct{})
		go k.runLocks()
	}
}

func (k *Keeper) runLocks() {
	for {
		k.mu.Lock()
		if !k.locksDirty || k.ctx.Err() != nil {
			k.lockRuns++
			close(k.locksIdle)
			k.locksIdle = nil
			k.mu.Unlock()
			return
		}
		k.locksDirty = false
		k.mu.Unlock()
		guard(k.refreshLocks)
	}
}

// WaitLocks returns once no lock file is being looked at, and how often that has ended. A
// refresh for what it found may still be running.
func (k *Keeper) WaitLocks(ctx context.Context) (runs int, err error) {
	for {
		k.mu.Lock()
		runs, idle := k.lockRuns, k.locksIdle
		k.mu.Unlock()
		if idle == nil {
			return runs, nil
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return runs, ctx.Err()
		}
	}
}

// refreshLocks brings every record up to date.
func (k *Keeper) refreshLocks() {
	k.mu.Lock()
	maps.DeleteFunc(k.locks, func(source string, _ *lockRecord) bool {
		return k.state != nil && !k.open[source] && !k.state.hasFile(source)
	})
	records := maps.Clone(k.locks)
	k.mu.Unlock()

	r := lockReader{ctx: k.ctx, compared: k.compared, repos: map[string]*lockRepo{}, committed: map[string]string{}}
	var touched []string
	for source, record := range records {
		look := r.look(source, record.uses)
		if look.print == record.print && look.print != "" {
			continue
		}
		found := r.changes(look)
		if k.ctx.Err() != nil {
			return
		}
		k.mu.Lock()
		if k.locks[source] == record {
			k.locks[source] = &lockRecord{uses: record.uses, found: found, print: look.print}
			if !slices.Equal(record.found, found) {
				touched = append(touched, source)
			}
		}
		k.mu.Unlock()
	}
	if len(touched) > 0 {
		k.Touch(touched...)
	}
}

// lockReader looks at lock files and commits, each repository once.
type lockReader struct {
	ctx       context.Context
	repos     map[string]*lockRepo // by top
	compared  map[string]bool      // whether a lock file differs, by commit, path, size and time
	committed map[string]string    // the Nix files in the last commit, by path
}

// lockRepo is what the files in .git say about a repository.
type lockRepo struct {
	print string // changes when HEAD does
	busy  bool   // a merge or a rebase has not ended
	head  string // the commit, "" if there is none
	asked bool   // head is known
}

// lockLook is what a look at the file system says about the lock files of a source.
type lockLook struct {
	source string // with symlinks resolved
	top    string // of the repository, "" without one
	files  [][]lockFile
	print  string // "" if a later write may go unnoticed
}

type lockFile struct {
	path  string // with symlinks resolved
	name  string // as the package manager calls it
	stamp string
	racy  bool
}

// look finds the lock files of uses without git.
func (r *lockReader) look(source string, uses []LockUse) lockLook {
	look := lockLook{files: make([][]lockFile, len(uses)), print: "none"}
	real, err := filepath.EvalSymlinks(source)
	if err != nil {
		return look
	}
	dotGit := nearest(filepath.Dir(real), ".git")
	if dotGit == "" {
		return look
	}
	look.source, look.top = real, filepath.Dir(dotGit)
	print := []string{real, look.top, r.repo(look.top).print}
	racy := false
	for i, use := range uses {
		look.files[i] = findLocks(dotGit, source, real, use)
		for _, file := range look.files[i] {
			print = append(print, strconv.Itoa(i), file.path, file.stamp)
			racy = racy || file.racy
		}
	}
	if look.print = fmt.Sprintf("%q", print); racy {
		look.print = ""
	}
	return look
}

// findLocks returns the lock files that use follows from, in the repository of dotGit.
// real is source with symlinks resolved.
func findLocks(dotGit, source, real string, use LockUse) []lockFile {
	if use.Src != "" {
		return locksIn(dotGit, filepath.Join(sourceBase(source), filepath.FromSlash(use.Src), filepath.FromSlash(use.Sub)), use.Attr)
	}
	for dir := filepath.Dir(real); ; dir = filepath.Dir(dir) {
		if files := locksIn(dotGit, filepath.Join(dir, filepath.FromSlash(use.Sub)), use.Attr); files != nil {
			return files
		}
		if dir == filepath.Dir(dotGit) || dir == filepath.Dir(dir) {
			return nil
		}
	}
}

func locksIn(dotGit, dir, attr string) (files []lockFile) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil
	}
	for _, group := range lockfile.For(attr) {
		for i, name := range group {
			path, err := filepath.EvalSymlinks(filepath.Join(dir, name))
			var info os.FileInfo
			if err == nil {
				info, err = os.Stat(path)
			}
			if err != nil || !info.Mode().IsRegular() {
				if i == 0 {
					break
				}
				continue
			}
			files = append(files, lockFile{path, name, stampText(info), isRacy(info)})
		}
		if len(files) > 0 {
			break
		}
	}
	if len(files) > 0 && nearest(dir, ".git") != dotGit {
		return nil // a submodule, or outside the repository
	}
	return files
}

func stampText(info os.FileInfo) string {
	return fmt.Sprint(info.Size(), " ", info.ModTime().UnixNano())
}

// repo reads the files that say which commit is checked out. A poll does this every
// time, so it takes no git.
func (r *lockReader) repo(top string) *lockRepo {
	if known := r.repos[top]; known != nil {
		return known
	}
	repo := &lockRepo{}
	r.repos[top] = repo
	read := func(path string) string {
		content, _ := vfs.ReadRegular(path)
		return strings.TrimSpace(string(content))
	}
	dir := filepath.Join(top, ".git")
	if link, ok := strings.CutPrefix(read(dir), "gitdir: "); ok { // a worktree or a submodule
		if dir = filepath.FromSlash(link); !filepath.IsAbs(dir) {
			dir = filepath.Join(top, dir)
		}
	}
	common := dir
	if link := read(filepath.Join(dir, "commondir")); link != "" {
		if common = filepath.FromSlash(link); !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
	}
	for _, name := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply"} {
		_, err := os.Lstat(filepath.Join(dir, name))
		repo.busy = repo.busy || err == nil
	}
	head := read(filepath.Join(dir, "HEAD"))
	print := []string{dir, strconv.FormatBool(repo.busy), head}
	if ref, ok := strings.CutPrefix(head, "ref: "); ok && filepath.IsLocal(filepath.FromSlash(ref)) {
		print = append(print, read(filepath.Join(common, filepath.FromSlash(ref))))
		if info, err := os.Stat(filepath.Join(common, "packed-refs")); err == nil {
			print = append(print, stampText(info))
		}
	}
	// Repositories with the newer format of refs have the commit only in there.
	print = append(print, read(filepath.Join(dir, "reftable", "tables.list")), read(filepath.Join(common, "reftable", "tables.list")))
	repo.print = fmt.Sprintf("%q", print)
	return repo
}

// changes compares the files of look with the last commit. When git fails, nothing has
// changed.
func (r *lockReader) changes(look lockLook) []LockChange {
	if look.top == "" || !slices.ContainsFunc(look.files, func(files []lockFile) bool { return len(files) > 0 }) {
		return nil
	}
	repo := r.repo(look.top)
	if !repo.asked && !repo.busy {
		out, _ := git(r.ctx, look.top, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
		repo.head, repo.asked = strings.TrimSpace(out), true
	}
	if repo.busy || repo.head == "" {
		return nil
	}
	found := make([]LockChange, len(look.files))
	some := false
	for i, files := range look.files {
		for _, file := range files {
			if !r.differs(look.top, repo.head, file) {
				continue
			}
			nix, ok := r.nixFile(look.top, repo.head, look.source)
			if !ok {
				return nil
			}
			name, _ := relTo(look.top, file.path)
			if filepath.Dir(file.path) == filepath.Dir(look.source) {
				name = filepath.Base(file.path)
			}
			found[i], some = LockChange{File: name, Nix: nix}, true
			break
		}
	}
	if !some {
		return nil
	}
	return found
}

// differs reports whether the dependencies in file are not those of the commit.
func (r *lockReader) differs(top, commit string, file lockFile) bool {
	key := fmt.Sprintf("%q", []string{commit, file.path, file.stamp})
	if known, ok := r.compared[key]; ok {
		return known
	}
	before, err := r.blob(top, commit, file.path)
	if err != nil {
		return false
	}
	after, err := vfs.ReadRegularAfter(file.path, func(size int64) error {
		if size > maxLock {
			return errors.New("too long")
		}
		return nil
	})
	same, ok := false, false
	if err == nil {
		same, ok = lockfile.Same(file.name, []byte(before), after)
	}
	differs := ok && !same
	if !file.racy {
		if len(r.compared) >= maxCompared {
			clear(r.compared)
		}
		r.compared[key] = differs
	}
	return differs
}

func (r *lockReader) nixFile(top, commit, path string) (string, bool) {
	if content, ok := r.committed[path]; ok {
		return content, true
	}
	content, err := r.blob(top, commit, path)
	if err != nil {
		return "", false
	}
	r.committed[path] = content
	return content, true
}

// blob returns the content of the file at path in a commit. It fails if the commit does
// not have the file, or a symlink instead.
func (r *lockReader) blob(top, commit, path string) (string, error) {
	rel, ok := relTo(top, path)
	if !ok {
		return "", errors.New("project: outside the repository")
	}
	out, err := git(r.ctx, top, "--literal-pathspecs", "ls-tree", "-z", "-l", "--full-tree", "--", commit, rel)
	if err != nil {
		return "", err
	}
	meta, name, _ := strings.Cut(strings.TrimSuffix(out, "\x00"), "\t")
	fields := strings.Fields(meta) // mode, type, object and size
	if name != rel || len(fields) != 4 || !strings.HasPrefix(fields[0], "100") {
		return "", errors.New("project: not a file of the commit")
	}
	if size, err := strconv.Atoi(fields[3]); err != nil || size > maxLock {
		return "", errors.New("project: too long")
	}
	return git(r.ctx, top, "cat-file", "blob", fields[2])
}
