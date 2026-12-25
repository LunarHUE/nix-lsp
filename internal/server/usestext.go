package server

import (
	"bytes"
	"context"
	"errors"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flakeref"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// usestext.go finds the uses of a flake output in scripts, workflows and the like. It
// reads them from the disk for each request and keeps nothing.

// maxText is the size of the largest file that is read. Nobody writes longer scripts,
// but data and logs have the same names.
const maxText = 1 << 20

// textUse is a use in a file that is not Nix code, of an output of a flake that is
// still to be found.
type textUse struct {
	file   project.TextFile
	ref    flakeref.Ref
	ranges []textpos.Range // of ref.Names
}

// textSearch is a question about the files that are not Nix code.
type textSearch interface {
	// output returns the flake and the last name of the output.
	output() (flake, name string)
	// resolve returns the full path of the output that ref names in that flake.
	resolve(ref flakeref.Ref) (path []string, ok bool)
	// reaches reports whether path leads to the output.
	reaches(path []string) bool
}

// usesInText returns the uses that searches ask for outside Nix code.
func usesInText(ctx context.Context, doc *document, searches []textSearch) ([]use, error) {
	if len(searches) == 0 {
		return nil, nil
	}
	var names []string
	for _, s := range searches {
		if _, name := s.output(); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	files := make(chan project.TextFile)
	var found []textUse
	var mu sync.Mutex
	var workers sync.WaitGroup
	for range min(searchWorkers, runtime.GOMAXPROCS(0)) {
		workers.Go(func() {
			for file := range files {
				if ctx.Err() != nil {
					continue
				}
				if uses := readText(file, names); len(uses) > 0 {
					mu.Lock()
					found = append(found, uses...)
					mu.Unlock()
				}
			}
		})
	}
	for file := range doc.state.TextFiles(ctx, flakeref.Reads) {
		files <- file
	}
	close(files)
	workers.Wait()
	flakes := &flakeReaders{doc: doc, readers: map[string]*outputs.Reader{}}
	var uses []use
	for _, u := range found {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, s := range searches {
			flake, last := s.output()
			for i, name := range u.ref.Names {
				if name != last {
					continue
				}
				output, ok := s.resolve(u.ref)
				// The other flakes come last, because reading them takes the longest.
				if ok && s.reaches(output[:len(output)-len(u.ref.Names)+i+1]) && flakes.meant(ctx, flake, u) {
					found := use{path: u.file.Path, r: u.ranges[i]}
					if !slices.Contains(uses, found) {
						uses = append(uses, found)
					}
				}
			}
		}
	}
	return uses, ctx.Err()
}

var errLongText = errors.New("the file is too long")

// readText returns the uses in a file that have one of names.
func readText(file project.TextFile, names []string) (uses []textUse) {
	content, err := vfs.ReadRegularAfter(file.Path, func(size int64) error {
		if size > maxText {
			return errLongText
		}
		return nil
	})
	named := func(name string) bool { return hasWord(content, name) }
	if err != nil || !slices.ContainsFunc(names, named) {
		return nil
	}
	var index *textpos.Index
	for _, ref := range flakeref.Read(file.Name, content) {
		if !slices.ContainsFunc(ref.Names, func(name string) bool { return slices.Contains(names, name) }) {
			continue
		}
		if index == nil {
			index = textpos.NewIndex(content)
		}
		u := textUse{file: file, ref: ref}
		for _, r := range ref.Ranges {
			u.ranges = append(u.ranges, index.RangeAt(r.Start, r.End))
		}
		uses = append(uses, u)
	}
	return uses
}

// hasWord reports whether content has name and not just longer words with it. It may have
// a dash before it, as in `${1:-name}`.
func hasWord(content []byte, name string) bool {
	part := func(c byte) bool {
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_'
	}
	if name == "" {
		return true
	}
	for at := 0; ; {
		i := bytes.Index(content[at:], []byte(name))
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(name)
		if (start == 0 || !part(content[start-1])) && (end == len(content) || !part(content[end]) && content[end] != '-') {
			return true
		}
		at = start + 1
	}
}

func (s *outputSearch) output() (flake, name string) { return s.flake, s.def.name }

func (s *outputSearch) resolve(ref flakeref.Ref) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, answer := ref.Find(s.outputs)
	return path, answer == flakeref.Found
}

// pathSearch finds the uses of the output at path.
type pathSearch struct {
	flake   string
	path    []string
	outputs *outputs.Reader
}

func (s *pathSearch) output() (flake, name string) { return s.flake, s.path[len(s.path)-1] }

func (s *pathSearch) resolve(ref flakeref.Ref) ([]string, bool) {
	path, answer := ref.Find(s.outputs)
	return path, answer == flakeref.Found
}

func (s *pathSearch) reaches(path []string) bool { return outputs.SamePath(path, s.path) }

// flakeReaders reads the flakes of the workspace other than the one of a search.
type flakeReaders struct {
	doc     *document
	readers map[string]*outputs.Reader
}

// meant reports whether a use can only be one of the flake at wanted, going by the place
// where the command runs.
func (f *flakeReaders) meant(ctx context.Context, wanted string, u textUse) bool {
	state := f.doc.state
	if u.ref.Sure {
		dir, ok := state.TopDir(u.ref.Dir)
		if !ok {
			return false
		}
		flake := filepath.Join(dir, "flake.nix")
		if u.ref.Exact {
			return flake == wanted
		}
		flake, ok = closestFlake(f.doc, flake)
		return ok && flake == wanted
	}
	if u.ref.Dir != "." {
		_, atTop := state.TopDir(u.ref.Dir)
		_, beside := state.TopDir(path.Join(path.Dir(u.file.Name), u.ref.Dir))
		if !atTop && !beside {
			return false
		}
	}
	// Nobody knows the place, so no other flake may have such an output.
	for _, dir := range state.FlakeDirs() {
		flake := filepath.Join(dir, "flake.nix")
		if flake == wanted {
			continue
		}
		r := f.readers[flake]
		if r == nil {
			r = newOutputsReader(ctx, f.doc, flake)
			f.readers[flake] = r
		}
		if _, answer := u.ref.Find(r); answer != flakeref.Absent {
			return false
		}
	}
	return true
}
