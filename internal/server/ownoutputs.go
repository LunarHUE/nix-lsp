package server

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// ownoutputs.go serves `self.packages.x86_64-linux.foo` and the like, whose
// definitions are in the closest flake.nix above the file.

// closestFlake returns the flake.nix that `self` in the file at path belongs to.
func closestFlake(doc *document, path string) (string, bool) {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		flake := filepath.Join(dir, "flake.nix")
		if doc.snap.Open[flake] != nil || inWorkspace(doc.state, flake) {
			return flake, true
		}
		if rel, ok := doc.state.Rel(dir); !ok || rel == "." {
			return "", false
		}
	}
}

// newOutputsReader answers questions about the outputs of flake, from the files of the
// workspace.
func newOutputsReader(ctx context.Context, doc *document, flake string) *outputs.Reader {
	return outputs.NewReader(flake, openOutputs(ctx, doc), func(path string) (map[string]string, bool) {
		if _, ok := doc.state.Rel(path); !ok {
			return nil, false
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, false
		}
		kinds := make(map[string]string, len(entries))
		for _, entry := range entries {
			switch mode := entry.Type(); {
			case mode.IsRegular():
				kinds[entry.Name()] = "regular"
			case mode.IsDir():
				kinds[entry.Name()] = "directory"
			case mode&fs.ModeSymlink != 0:
				kinds[entry.Name()] = "symlink"
			default:
				kinds[entry.Name()] = "unknown"
			}
		}
		return kinds, true
	})
}

// openOutputs reads the workspace files that a question about outputs leads to.
// Buffers win over the disk. It finds nothing more once ctx is done, so check that
// afterwards.
func openOutputs(ctx context.Context, doc *document) outputs.Open {
	files := map[string]*facts.File{doc.path: doc.file}
	return func(path string) (string, *syntax.Tree, *scopes.File) {
		for _, name := range []string{path, filepath.Join(path, "default.nix")} {
			file, known := files[name]
			if !known {
				if _, ok := doc.state.Rel(name); ok || doc.snap.Open[name] != nil {
					file = doc.snap.file(name)
				}
				files[name] = file
			}
			if file == nil {
				continue
			}
			names, err := file.Scopes(ctx)
			if err != nil {
				return "", nil, nil
			}
			tree, err := file.Tree(ctx)
			if err != nil {
				return "", nil, nil
			}
			return name, tree, names
		}
		return "", nil, nil
	}
}

// ownOutputAt returns the flake and the output that the name at pos stands for.
// The path is empty for a name of the flake itself.
func ownOutputAt(ctx context.Context, doc *document, pos syntax.Position) (flake string, path []string, ok bool, err error) {
	if !doc.isNix() || !namesFlake(doc.file.Content()) {
		return "", nil, false, nil
	}
	if flake, ok = closestFlake(doc, doc.path); !ok {
		return "", nil, false, nil
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return "", nil, false, err
	}
	ref, segment, ok := outputs.ReferenceAt(doc.tree, file, pos)
	if !ok {
		return "", nil, false, nil
	}
	return flake, ref.Path[:segment+1], true, nil
}

// flakeName matches what stands for the flake in a file that uses its outputs.
// Packages with several outputs say `outputs = [ ... ];`, which is not that.
var flakeName = regexp.MustCompile(`\bself\b|\boutputs\s*[^=\s]`)

func namesFlake(content []byte) bool {
	// Most files have neither word, and looking for them is faster.
	return (bytes.Contains(content, []byte("self")) || bytes.Contains(content, []byte("outputs"))) && flakeName.Match(content)
}

// ownOutputDefinitions returns where the flake defines the output at pos. Any other
// name can be one that a module of the workspace declares as an option.
func (h *Handler) ownOutputDefinitions(ctx context.Context, doc *document, pos syntax.Position) ([]Location, error) {
	flake, path, ok, err := ownOutputAt(ctx, doc, pos)
	if err != nil {
		return nil, err
	}
	if !ok {
		if !doc.isNix() {
			return nil, nil
		}
		return h.optionDefinitions(ctx, doc, pos)
	}
	if len(path) == 0 {
		return []Location{{URI: address(doc.snap, flake).URI}}, nil
	}
	return locateOutput(ctx, doc, flake, path)
}

func locateOutput(ctx context.Context, doc *document, flake string, path []string) ([]Location, error) {
	var locations []Location
	found, _ := newOutputsReader(ctx, doc, flake).Locate(path)
	for _, at := range found {
		location := Location{URI: address(doc.snap, at.Path).URI, Range: toProtocolRange(at.Range)}
		if !slices.Contains(locations, location) {
			locations = append(locations, location)
		}
	}
	return locations, ctx.Err()
}

// ownOutputReferences returns every use of the output at pos in the files of the
// same flake, and in scripts and the like. It keeps nothing of the files it reads, and
// parses only those whose text has the names.
func ownOutputReferences(ctx context.Context, doc *document, pos syntax.Position, includeDeclaration bool) ([]Location, error) {
	flake, path, ok, err := ownOutputAt(ctx, doc, pos)
	if err != nil || !ok || len(path) == 0 {
		return nil, err
	}
	var locations []Location
	if includeDeclaration {
		if locations, err = locateOutput(ctx, doc, flake, path); err != nil {
			return nil, err
		}
	}
	files := doc.state.Files
	if !inWorkspace(doc.state, doc.path) {
		files = append([]string{doc.path}, files...)
	}
	for _, name := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if filepath.Ext(name) != ".nix" {
			continue
		}
		if closest, ok := closestFlake(doc, name); !ok || closest != flake {
			continue
		}
		file := doc.snap.file(name)
		if file == nil || !namesOutput(file.Content(), path) {
			continue
		}
		scope, err := file.Scopes(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			continue // one bad file must not hide the others
		}
		tree, err := file.Tree(ctx)
		if err != nil {
			return nil, err
		}
		for _, ref := range outputs.References(tree, scope) {
			if r, ok := ref.Names(path); ok {
				locations = append(locations, Location{URI: address(doc.snap, name).URI, Range: toProtocolRange(r)})
			}
		}
	}
	uses, err := usesInText(ctx, doc, []textSearch{&pathSearch{flake, path, newOutputsReader(ctx, doc, flake)}})
	if err != nil {
		return nil, err
	}
	sortUses(uses)
	return append(locations, located(doc.snap, uses)...), nil
}

// namesOutput reports whether a file with content can name the output at path. A
// system in the path is often computed, so only the first and last names count.
func namesOutput(content []byte, path []string) bool {
	if !namesFlake(content) || !bytes.Contains(content, []byte(path[0])) {
		return false
	}
	return len(path) < 3 || bytes.Contains(content, []byte(path[len(path)-1]))
}

// ownOutputCompletion offers the names after `self.` that the flake spells out, or
// nil when pos is not in such a path.
func ownOutputCompletion(ctx context.Context, doc *document, pos syntax.Position) (*CompletionList, error) {
	if !namesFlake(doc.file.Content()) {
		return nil, nil
	}
	flake, ok := closestFlake(doc, doc.path)
	if !ok {
		return nil, nil
	}
	word, trees := scopes.CompletionTreesWith(doc.tree, pos, "x")
	for tree := range trees {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		file := scopes.AnalyzeIn(doc.snap.Dialect, tree)
		ref, segment, ok := outputs.ReferenceAt(tree, file, word.Start)
		if !ok || segment < 0 || ref.Ranges[segment].Start != word.Start {
			continue
		}
		read := openOutputs(ctx, doc)
		names := outputs.Names(flake, ref.Path[:segment], func(path string) (string, *syntax.Tree, *scopes.File) {
			if path == doc.path {
				return path, tree, file // it parses better than the half-typed text
			}
			return read(path)
		})
		typed := doc.tree.Content()[doc.tree.OffsetAt(word.Start):doc.tree.OffsetAt(pos)]
		return setNameCompletion(scopes.CompletionContext{Names: names, Partial: string(typed), Replace: word}), ctx.Err()
	}
	return nil, ctx.Err()
}
