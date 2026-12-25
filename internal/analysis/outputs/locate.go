package outputs

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Open returns a parsed file, or a nil tree when it cannot be read. path may be a
// directory, which stands for its default.nix. resolved is the file's own path.
type Open func(path string) (resolved string, tree *syntax.Tree, file *scopes.File)

// Location is a Definition in the file at Path.
type Location struct {
	Path string
	Definition
	// Target is the path of Definition.File, or "". It may be a directory.
	Target string
}

// maxFiles bounds the files one Locate reads.
const maxFiles = 1000

// question asks one module file about the names of a path.
type question struct {
	path  string
	args  int
	names []string
}

// ReadDir returns what builtins.readDir gives for a directory.
type ReadDir func(path string) (entries map[string]string, ok bool)

// Reader answers questions about the outputs of one flake. It keeps the files that it
// reads. It is not safe for concurrent use.
type Reader struct {
	flake   string
	open    Open
	readDir ReadDir

	sources map[string]*source // nil for a file that cannot be read
	common  *walker
	located map[string]answer
}

type answer struct {
	locations []Location
	known     bool
}

// NewReader returns a reader for the flake.nix at flake. readDir may be nil.
func NewReader(flake string, open Open, readDir ReadDir) *Reader {
	return &Reader{flake: flake, open: open, readDir: readDir, sources: map[string]*source{}, located: map[string]answer{}}
}

// walker returns the walker of r with the fuel for one question.
func (r *Reader) walker() *walker {
	if r.common == nil {
		r.common = newWalker()
		r.common.enter, r.common.readDir = r.source, r.readDir
	}
	r.common.fuel = maxFilesFuel
	return r.common
}

func (r *Reader) source(path string) *source {
	if s, ok := r.sources[path]; ok {
		return s
	}
	var s *source
	if len(r.sources) < maxFiles {
		if resolved, tree, file := r.open(path); tree != nil && file != nil {
			if s = r.sources[resolved]; s == nil {
				s = newSource(resolved, tree.Body(), file)
				r.sources[resolved] = s
			}
		}
	}
	r.sources[path] = s
	return s
}

// Locate returns every definition of an output, starting from flake.nix and going
// on in the files that it imports.
func Locate(flakePath string, path []string, open Open) []Location {
	found, _ := NewReader(flakePath, open, nil).Locate(path)
	return found
}

// Locate returns every definition of an output. If there is none, known says that the
// flake has no such output. Otherwise it may have one that cannot be read.
func (r *Reader) Locate(path []string) (found []Location, known bool) {
	key := strings.Join(path, "\x00")
	if a, ok := r.located[key]; ok {
		return a.locations, a.known
	}
	known = r.ask(path, func(o *Outputs, at string, names []string) (all bool) {
		defs, all := o.find(names)
		for _, d := range defs {
			l := Location{Path: at, Definition: d}
			if d.in != nil {
				l.Path = d.in.path
			}
			if d.File != nil {
				l.Target = target(l.Path, *d.File)
			}
			if len(d.Rest) == 0 {
				found = append(found, l)
			}
		}
		return all
	})
	r.located[key] = answer{found, known}
	return found, known
}

// Names returns the sorted names directly below path that the flake spells out,
// in flake.nix or in the files that it imports. An empty path asks for the outputs.
func Names(flakePath string, path []string, open Open) []string {
	return NewReader(flakePath, open, nil).Names(path)
}

// Names returns the sorted names directly below path that the flake spells out.
func (r *Reader) Names(path []string) []string {
	var found []string
	r.ask(path, func(o *Outputs, _ string, names []string) bool {
		found = append(found, o.names(names)...)
		return true
	})
	slices.Sort(found)
	return slices.Compact(found)
}

// ask puts the question about path to flake.nix and to the modules it reads. known is
// false if one of them did not know, or could not be read.
func (r *Reader) ask(path []string, answer func(o *Outputs, at string, names []string) (known bool)) (known bool) {
	queue := []question{{path: r.flake, names: path}}
	seen := map[string]bool{}
	known = true
	for n := 0; n < len(queue) && n <= maxFiles; n++ {
		q := queue[n]
		from := r.source(q.path)
		if from == nil {
			known = false
			continue
		}
		key := fmt.Sprintf("%q %d", from.path, q.args)
		if seen[key] {
			continue
		}
		seen[key] = true
		o := &Outputs{reader: r}
		if n == 0 {
			o.root = flakeRoot(from)
		} else {
			o.root = value{kind: moduleValue, args: []value{importRoot(from, q.args)}}
		}
		all := answer(o, from.path, q.names)
		known = known && all
		for _, m := range o.Modules() {
			queue = append(queue, question{path: target(from.path, m), args: m.Args, names: q.names})
		}
	}
	return known && len(queue) <= maxFiles
}

// target returns the path that f names in the file at path.
func target(path string, f File) string {
	if f.path != "" {
		return f.path
	}
	return filepath.Join(filepath.Dir(path), filepath.FromSlash(f.Literal))
}
