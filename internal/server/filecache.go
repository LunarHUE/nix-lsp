package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// fileCache remembers from one run to the next which files of a workspace had
// nothing to report, so that the first pass need not parse them again.
//
// An answer is found by a hash of all that it follows from: the program, the dialect,
// the nixpkgs data and the content of the file. So there is nothing to invalidate. What
// follows from other files is not in it: an entry has the paths that the file names,
// and desired asks the Keeper about them as for any file. A file with a diagnostic gets
// no entry. There are few of those, and to place a diagnostic takes the tree.
//
// It works for the first pass over the workspace only. After that it is empty, since an
// idle server should not hold what it may never need. A nil fileCache has no entries
// and takes none.
type fileCache struct {
	dir string // for the files of all workspaces, "" to keep nothing

	once   sync.Once // for start
	mu     sync.Mutex
	open   bool // between start and finish
	path   string
	magic  []byte
	known  []string          // the keys of the last run, those used last first
	stored map[string][]byte // their entries
	used   map[string][]byte // the entries of this run
	added  bool              // used has some that stored lacks
	hashes map[any]string    // of the nixpkgs data, by its address
}

const (
	hashSize = 16
	// maxCache is the longest file to read. That of nixpkgs has 20 MB.
	maxCache = 256 << 20
	// cacheMaxAge is when the results of a workspace that nobody opens go away.
	cacheMaxAge = 30 * 24 * time.Hour
)

// savedFile is what desired needs of a file without diagnostics.
type savedFile struct {
	refs, files []string // the literals of the paths it imports, and of those it reads
	names       symbols.Signature
	// usesPackages reports that the answer holds for one state of the packages, which
	// packages is the hash of.
	usesPackages bool
	packages     string
}

func hashOf(parts ...[]byte) string {
	h := sha256.New()
	for _, part := range parts {
		h.Write(binary.AppendUvarint(nil, uint64(len(part))))
		h.Write(part)
	}
	return string(h.Sum(nil)[:hashSize])
}

// start reads what the last run left for the workspace at root. Only the first call
// does, and the others wait for it.
func (c *fileCache) start(root string) {
	if c.dir != "" && root != "" {
		c.once.Do(func() { c.load(root) })
	}
}

func (c *fileCache) load(root string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	program, err := hashProgram()
	if err != nil {
		return // without it an answer of another version could pass for one of this
	}
	c.path = filepath.Join(c.dir, hex.EncodeToString([]byte(hashOf([]byte(root))))+".cache")
	c.magic = append([]byte("nixls files\n"), program...)
	c.open, c.used, c.hashes = true, map[string][]byte{}, map[any]string{}
	data, err := vfs.ReadRegularAfter(c.path, func(size int64) error {
		if size > maxCache {
			return errors.New("too long")
		}
		return nil
	})
	if err == nil {
		c.known, c.stored = readEntries(data, c.magic)
	}
}

// hashProgram hashes the running program. Linux has it even after an update has
// replaced the file.
func hashProgram() ([]byte, error) {
	file, err := os.Open("/proc/self/exe")
	if err != nil {
		path, err := os.Executable()
		if err != nil {
			return nil, err
		}
		if file, err = os.Open(path); err != nil {
			return nil, err
		}
	}
	defer file.Close()
	h := sha256.New()
	_, err = io.Copy(h, file)
	return h.Sum(nil), err
}

// readEntries returns the entries in data, the content of a cache file, and their keys in
// order. It returns none if the file is not complete or if another program wrote it.
func readEntries(data, magic []byte) ([]string, map[string][]byte) {
	if len(data) < len(magic)+sha256.Size || !bytes.HasPrefix(data, magic) {
		return nil, nil
	}
	data, sum := data[:len(data)-sha256.Size], data[len(data)-sha256.Size:]
	if want := sha256.Sum256(data); !bytes.Equal(sum, want[:]) {
		return nil, nil
	}
	var keys []string
	entries := map[string][]byte{}
	for in := (decoder{data[len(magic):]}); len(in.rest) > 0; {
		key, entry := string(in.take(hashSize)), in.bytes()
		if in.rest == nil {
			break
		}
		keys = append(keys, key)
		entries[key] = entry
	}
	return keys, entries
}

// dataHash returns the hash of a nixpkgs dataset. It keeps the hash, because the index has
// some megabytes.
func dataHash[T dataset.Index](c *fileCache, data *dataset.Snapshot[T]) string {
	if data == nil {
		return hashOf()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if hash, ok := c.hashes[data]; ok {
		return hash
	}
	hash := hashOf(fmt.Appendf(nil, "%+v", data.ID), data.Index.Bytes())
	if c.hashes != nil {
		c.hashes[data] = hash
	}
	return hash
}

// key returns the key of a closed file with that content, or "" if the cache is not in
// use.
func (c *fileCache) key(snap *Snapshot, nixpkgs *flakeData, content []byte) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	open := c.open
	c.mu.Unlock()
	if !open {
		return ""
	}
	return hashOf(fmt.Appendf(nil, "%+v %+v", snap.Dialect, nixpkgs.Releases), []byte(dataHash(c, nixpkgs.Options)), content)
}

// find returns the entry for key.
func (c *fileCache) find(key string, nixpkgs *flakeData) (savedFile, bool) {
	if key == "" {
		return savedFile{}, false
	}
	c.mu.Lock()
	entry := c.stored[key]
	c.mu.Unlock()
	saved, ok := decodeFile(entry)
	if !ok || saved.usesPackages && saved.packages != dataHash(c, nixpkgs.Packages) {
		return savedFile{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open {
		c.used[key] = entry
	}
	return saved, true
}

// put records the answer for key.
func (c *fileCache) put(key string, saved savedFile, nixpkgs *flakeData) {
	if key == "" {
		return
	}
	if saved.usesPackages {
		saved.packages = dataHash(c, nixpkgs.Packages)
	}
	entry := saved.encode()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open {
		c.used[key] = entry
		// noneAbroad can say no about a file that has nothing to report, every time.
		c.added = c.added || !bytes.Equal(c.stored[key], entry)
	}
}

// finish writes the entries to disk and drops them. Those that this run did not use may
// be of another branch, so as many of them stay as there are used ones.
func (c *fileCache) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.open {
		return
	}
	if c.added {
		if err := c.write(); err != nil {
			fmt.Fprintf(os.Stderr, "nixls: results are not kept for the next start: %v\n", err)
		}
	} else if len(c.used) > 0 {
		now := time.Now()
		_ = os.Chtimes(c.path, now, now) // for sweepCache
	}
	sweepCache(c.dir)
	c.open, c.known, c.stored, c.used, c.hashes = false, nil, nil, nil, nil
}

// write replaces the file in one rename, so a reader never sees a part of it. If two
// servers have the same workspace open, the last one wins.
func (c *fileCache) write() error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	data := slices.Clone(c.magic)
	add := func(key string, entry []byte) {
		data = append(append(data, key...), binary.AppendUvarint(nil, uint64(len(entry)))...)
		data = append(data, entry...)
	}
	for key, entry := range c.used {
		add(key, entry)
	}
	room := len(c.used)
	for _, key := range c.known {
		if c.used[key] == nil && room > 0 {
			add(key, c.stored[key])
			room--
		}
	}
	sum := sha256.Sum256(data)
	tmp, err := os.CreateTemp(c.dir, "files-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(data, sum[:]...))
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), c.path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// sweepCache deletes what no server has used for a long time.
func sweepCache(dir string) {
	names, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, name := range names {
		if info, err := os.Lstat(name); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > cacheMaxAge {
			os.Remove(name)
		}
	}
}

func (f savedFile) encode() []byte {
	var out []byte
	put := func(part []byte) { out = append(binary.AppendUvarint(out, uint64(len(part))), part...) }
	if f.usesPackages {
		put([]byte(f.packages))
	} else {
		put(nil)
	}
	put(f.names.Append(nil))
	for _, list := range [][]string{f.refs, f.files} {
		out = binary.AppendUvarint(out, uint64(len(list)))
		for _, literal := range list {
			put([]byte(literal))
		}
	}
	return out
}

func decodeFile(entry []byte) (f savedFile, ok bool) {
	in := decoder{entry}
	f.packages = string(in.bytes())
	f.usesPackages = f.packages != ""
	names, ok := symbols.ReadSignature(in.bytes())
	f.names = names
	for _, list := range []*[]string{&f.refs, &f.files} {
		for range in.length() {
			*list = append(*list, string(in.bytes()))
		}
	}
	return f, ok && in.rest != nil
}

// decoder reads what encode wrote. After a read past the end, rest is nil and every
// later read is empty.
type decoder struct{ rest []byte }

func (d *decoder) take(n int) []byte {
	if n > len(d.rest) {
		d.rest = nil
		return nil
	}
	taken := d.rest[:n:n]
	d.rest = d.rest[n:]
	return taken
}

// length reads a number of things that each take a byte or more.
func (d *decoder) length() int {
	n, size := binary.Uvarint(d.rest)
	if size <= 0 || n > uint64(len(d.rest)) {
		d.rest = nil
		return 0
	}
	d.rest = d.rest[size:]
	return int(n)
}

func (d *decoder) bytes() []byte { return d.take(d.length()) }

// refsOf returns references with those literals, without the place in the file.
func refsOf(literals []string) []imports.Ref {
	refs := make([]imports.Ref, len(literals))
	for i, literal := range literals {
		refs[i].Literal = literal
	}
	return refs
}

func literalsOf(refs []imports.Ref) []string {
	literals := make([]string, len(refs))
	for i, ref := range refs {
		literals[i] = ref.Literal
	}
	return literals
}
