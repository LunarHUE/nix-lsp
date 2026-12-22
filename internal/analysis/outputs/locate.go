package outputs

import (
	"fmt"
	"path/filepath"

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

// Locate returns every definition of an output, starting from flake.nix and going
// on in the files that it imports.
func Locate(flakePath string, path []string, open Open) []Location {
	type question struct {
		path   string
		args   int
		module bool
		names  []string
	}
	resolved, tree, file := open(flakePath)
	if tree == nil {
		return nil
	}
	var found []Location
	var queue []question
	seen := map[string]bool{}
	answer := func(o *Outputs, at string, names []string) {
		for _, d := range o.Find(names) {
			l := Location{Path: at, Definition: d}
			if d.File != nil {
				l.Target = filepath.Join(filepath.Dir(at), filepath.FromSlash(d.File.Literal))
			}
			if len(d.Rest) > 0 {
				queue = append(queue, question{path: l.Target, args: d.File.Args, names: d.Rest})
			} else {
				found = append(found, l)
			}
		}
		for _, m := range o.Modules() {
			target := filepath.Join(filepath.Dir(at), filepath.FromSlash(m.Literal))
			queue = append(queue, question{path: target, args: m.Args, module: true, names: names})
		}
	}
	answer(Of(tree, file), resolved, path)
	for n := 0; n < len(queue) && n < maxFiles; n++ {
		q := queue[n]
		resolved, tree, file := open(q.path)
		if tree == nil {
			continue
		}
		q.path = resolved
		if key := fmt.Sprintf("%q %d %v %q", q.path, q.args, q.module, q.names); seen[key] {
			continue
		} else {
			seen[key] = true
		}
		if q.module {
			answer(OfModule(tree, file, q.args), resolved, q.names)
		} else {
			answer(OfImport(tree, file, q.args), resolved, q.names)
		}
	}
	return found
}
