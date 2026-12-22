package outputs

import (
	"fmt"
	"path/filepath"
	"slices"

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

// question asks one file about the names of a path.
type question struct {
	path   string
	args   int
	module bool
	names  []string
}

// Locate returns every definition of an output, starting from flake.nix and going
// on in the files that it imports.
func Locate(flakePath string, path []string, open Open) []Location {
	var found []Location
	ask(flakePath, path, open, func(o *Outputs, at string, names []string) (more []question) {
		for _, d := range o.Find(names) {
			l := Location{Path: at, Definition: d}
			if d.File != nil {
				l.Target = target(at, *d.File)
			}
			if len(d.Rest) > 0 {
				more = append(more, question{path: l.Target, args: d.File.Args, names: d.Rest})
			} else {
				found = append(found, l)
			}
		}
		return more
	})
	return found
}

// Names returns the sorted names directly below path that the flake spells out,
// in flake.nix or in the files that it imports. An empty path asks for the outputs.
func Names(flakePath string, path []string, open Open) []string {
	var found []string
	ask(flakePath, path, open, func(o *Outputs, at string, names []string) (more []question) {
		below, files := o.names(names)
		found = append(found, below...)
		for _, f := range files {
			more = append(more, question{path: target(at, f.file), args: f.file.Args, names: f.rest})
		}
		return more
	})
	slices.Sort(found)
	return slices.Compact(found)
}

// ask puts the question about path to flake.nix, to the modules it reads and to
// every file that an answer leads to.
func ask(flakePath string, path []string, open Open, answer func(o *Outputs, at string, names []string) []question) {
	queue := []question{{path: flakePath, names: path}}
	seen := map[string]bool{}
	for n := 0; n < len(queue) && n <= maxFiles; n++ {
		q := queue[n]
		resolved, tree, file := open(q.path)
		if tree == nil {
			continue
		}
		key := fmt.Sprintf("%q %d %v %q", resolved, q.args, q.module, q.names)
		if seen[key] {
			continue
		}
		seen[key] = true
		var o *Outputs
		switch {
		case n == 0:
			o = Of(tree, file)
		case q.module:
			o = OfModule(tree, file, q.args)
		default:
			o = OfImport(tree, file, q.args)
		}
		queue = append(queue, answer(o, resolved, q.names)...)
		for _, m := range o.Modules() {
			queue = append(queue, question{path: target(resolved, m), args: m.Args, module: true, names: q.names})
		}
	}
}

// target returns the path that f names in the file at path.
func target(path string, f File) string {
	return filepath.Join(filepath.Dir(path), filepath.FromSlash(f.Literal))
}
