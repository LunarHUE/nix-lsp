package gotests

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeUnknownGoTest is on the name of a Go test that does not exist.
const CodeUnknownGoTest = "unknown-go-test"

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// Find returns the tests that m, a name in the file at path, stands for: those of the
// packages that the code around it names, or else all of the workspace.
func Find(ctx context.Context, tree *syntax.Tree, names *scopes.File, path string, state *project.State, cache *Cache, m Mention) ([]Place, error) {
	if state == nil || state.Root == "" {
		return nil, nil
	}
	v := cache.look(state)
	wanted := map[string]bool{m.Name: true}
	if near := foldersOf(state.Root, path, group{node: m.node, flag: m.start}.packageWords(tree, names)); near != nil {
		for _, t := range near {
			if err := v.visit(ctx, t); err != nil {
				return nil, err
			}
		}
		if places := locate(m.Name, v.places(wanted, near)[m.Name]); len(places) > 0 {
			return places, nil
		}
	}
	if err := v.visitAll(ctx); err != nil {
		return nil, err
	}
	return locate(m.Name, v.places(wanted, nil)[m.Name]), nil
}

// Result is what Check found.
type Result struct {
	Findings []diag.Published
	// Uses reports that the findings depend on Go files, and Stamps has some of those and
	// their folders, as project.Keeper.TrackFiles takes them.
	Uses   bool
	Stamps map[string]string
}

// Check reports the names in the file at path that must be tests of the workspace, but are
// not. The only error is the end of ctx.
func Check(ctx context.Context, tree *syntax.Tree, names *scopes.File, path string, state *project.State, cache *Cache) (Result, error) {
	result := Result{Stamps: map[string]string{}}
	if tree.Root().HasError() || state == nil || state.Root == "" || !Applies(tree.Content()) {
		return result, nil
	}
	if _, inside := slices.BinarySearch(state.Files, path); !inside {
		return result, nil
	}
	v := cache.look(state)
	var findings []diag.Finding
	for _, g := range groups(tree) {
		near := foldersOf(state.Root, path, g.packageWords(tree, names))
		if g.pattern && near == nil && len(g.uses) < 3 || foreign(tree, names, g.node) {
			continue
		}
		result.Uses = true
		found, err := v.check(ctx, tree, names, g, near, result.Stamps)
		if err != nil {
			return Result{}, err
		}
		findings = append(findings, found...)
	}
	result.Findings = diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, findings)
	return result, nil
}

// check looks for the names of g, first in near, the packages that the code names. It adds
// to stamps the files that the answer follows from.
func (v *view) check(ctx context.Context, tree *syntax.Tree, names *scopes.File, g group, near []folder, stamps map[string]string) ([]diag.Finding, error) {
	wanted := map[string]bool{}
	for _, u := range g.uses {
		wanted[u.name] = true
	}
	if found, ok := v.cache.stillThere(v.state.Root, wanted); ok {
		maps.Copy(stamps, found)
		return nil, nil
	}
	for _, t := range near {
		if err := v.visit(ctx, t); err != nil {
			return nil, err
		}
	}
	known := v.places(wanted, near)
	if len(known) < len(wanted) {
		if err := v.visitAll(ctx); err != nil {
			return nil, err
		}
		known = v.places(wanted, nil)
	}
	v.cache.remember(known)
	for _, places := range known {
		for _, p := range places {
			stamps[p.path] = v.files[p.path].stamp
		}
	}
	if len(known) == len(wanted) || v.unsure || v.isIgnored(wanted, known) || !v.belongs(g, near, known, len(wanted)-len(known), stamps) {
		return nil, nil
	}
	var findings []diag.Finding
	for _, u := range g.uses {
		if len(known[u.name]) > 0 {
			continue
		}
		message := "no Go test in this workspace is called `" + u.name + "`"
		var fixes []string
		if name, ok := v.nearest(u.name); ok && !wanted[name] {
			message += ". Did you mean `" + name + "`?"
			fixes = []string{name}
		}
		r := syntax.Range{Start: tree.PositionAt(u.start), End: tree.PositionAt(u.end)}
		findings = append(findings, diag.New(r, syntax.SeverityWarning, CodeUnknownGoTest, message, fixes...))
	}
	return findings, nil
}

// maxIgnored bounds the ignored folders to look at.
const maxIgnored = 2000

// isIgnored reports whether a folder that git ignores has one of the wanted names that are
// not known. A build may put its tests there.
func (v *view) isIgnored(wanted map[string]bool, known map[string][]place) bool {
	queue := slices.Clone(v.state.IgnoredDirs())
	for n := 0; n < len(queue) && n < maxIgnored; n++ {
		entry := v.cache.dir(queue[n])
		for _, name := range entry.files {
			for _, f := range v.cache.file(filepath.Join(queue[n], name)).funcs {
				if wanted[f.Name] && len(known[f.Name]) == 0 {
					return true
				}
			}
		}
		for _, name := range entry.dirs {
			if dir := filepath.Join(queue[n], name); !project.SkipsDir(name) && len(queue) < maxIgnored {
				queue = append(queue, dir)
			}
		}
	}
	return false
}

// belongs reports whether g certainly names tests of the workspace: at least two others are
// in one package, and most exist, or a pattern is for packages that have tests. It adds
// the files of those packages to stamps, since the missing test may turn up there.
func (v *view) belongs(g group, near []folder, known map[string][]place, missing int, stamps map[string]string) bool {
	count := map[string]int{} // names by folder
	for _, places := range known {
		var dirs []string
		for _, p := range places {
			if dir := filepath.Dir(p.path); !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
				count[dir]++
			}
		}
	}
	sure := false
	for dir, n := range count {
		if n < 2 || missing > len(known) {
			continue
		}
		sure = true
		v.track(folder{dir, false}, stamps)
	}
	if g.pattern && near != nil {
		tested := true
		for _, t := range near {
			has := false
			for path, file := range v.files {
				has = has || t.holds(path) && len(file.funcs) > 0
			}
			tested = tested && has
		}
		if tested {
			sure = true
			for _, t := range near {
				v.track(t, stamps)
			}
		}
	}
	return sure
}

// maxTracked bounds the files whose changes a Nix file waits for.
const maxTracked = 2000

func (v *view) track(t folder, stamps map[string]string) {
	for dir, entry := range v.dirs {
		if dir != t.dir && !t.holds(dir) || len(stamps) > maxTracked {
			continue
		}
		stamps[dir] = entry.stamp
		for _, name := range entry.files {
			path := filepath.Join(dir, name)
			stamps[path] = v.files[path].stamp
		}
	}
}

// nearest returns the only test that is one typing mistake away from name.
func (v *view) nearest(name string) (found string, ok bool) {
	for _, file := range v.files {
		for _, f := range file.funcs {
			if f.Method || f.Name == found || !editdist.OneMistake(name, f.Name) {
				continue
			}
			if found != "" {
				return "", false
			}
			found = f.Name
		}
	}
	return found, found != ""
}
