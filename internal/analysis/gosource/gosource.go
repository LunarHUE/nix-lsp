// Package gosource finds Go packages that a build needs and its source leaves out.
// `go build` works in the checkout then, but the sandbox has only what the
// `lib.fileset` source lists. A build with any part that the file does not tell gets
// no finding.
package gosource

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeSourceMissingPackage is on a source that leaves out a package.
const CodeSourceMissingPackage = "source-missing-package"

// Project is what the caller knows about the workspace.
type Project struct {
	// Root bounds the search for the directory that a parameter stands for. With ""
	// there is no search.
	Root string
	// Ignored reports whether git ignores a directory, so that adding it to the source
	// may not help. It may be nil. Only a directory that would get a finding is asked
	// about.
	Ignored func(ctx context.Context, dir string) bool
}

// Applies reports whether Check can find anything in a file. It is cheap, and most
// files need nothing else.
func Applies(content []byte) bool {
	return bytes.Contains(content, []byte("toSource")) && bytes.Contains(content, []byte("subPackages"))
}

// unreadable lists the arguments that change the source, or what go compiles, in a way
// that this package does not follow. The hooks among them run before the build and can
// write the missing files.
var unreadable = []string{
	"modRoot", "sourceRoot", "srcs", "GOOS", "GOARCH", "buildFlagsArray",
	"unpackPhase", "postUnpack", "patches", "prePatch", "patchPhase", "postPatch",
	"preConfigure", "configurePhase", "postConfigure", "preBuild", "buildPhase",
}

// Check returns the packages that the builds in tree need and do not get, in source
// order. names is the scope analysis of tree, and file the path of the Nix file. The
// only error is the end of ctx.
func Check(ctx context.Context, tree *syntax.Tree, names *scopes.File, file string, project Project, files *Cache) ([]mistakes.Finding, error) {
	if tree == nil || names == nil || tree.Root().HasError() || !Applies(tree.Content()) {
		return nil, nil
	}
	var found []mistakes.Finding
	seen := map[int]bool{}
	for _, set := range candidates(tree) {
		if seen[set.StartByte()] {
			continue
		}
		seen[set.StartByte()] = true
		e := &evaluator{tree: tree, file: names, dir: filepath.Dir(file)}
		b, ok := e.build(set)
		if !ok || !b.locate(project.Root, files.Disk) {
			continue
		}
		missing, err := b.missing(ctx, files)
		if err != nil {
			return nil, err
		}
		for _, m := range missing {
			if project.Ignored != nil && project.Ignored(ctx, b.path(m.dir)) {
				continue
			}
			importer := m.importer
			if importer == "." {
				importer = "the root package"
			}
			f := mistakes.Finding{Diagnostic: syntax.Diagnostic{
				Range: b.at, Severity: syntax.SeverityWarning, Code: CodeSourceMissingPackage,
				Message: fmt.Sprintf("the source leaves out %s, which %s imports; the build will not find it", m.dir, importer),
			}}
			if edits := b.fix(m); len(edits) > 0 {
				f.Title, f.Edits = "Add "+m.dir+" to the source", edits
			}
			found = append(found, f)
		}
	}
	slices.SortStableFunc(found, func(a, b mistakes.Finding) int {
		return cmp.Or(cmp.Compare(a.Range.Start.Line, b.Range.Start.Line), cmp.Compare(a.Range.Start.Character, b.Range.Start.Character))
	})
	return found, ctx.Err()
}

// candidates returns the attribute sets that define subPackages.
func candidates(tree *syntax.Tree) (sets []syntax.Node) {
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() == "identifier" && n.Text() == "subPackages" {
			// The name, its path, the entry and the list of entries.
			for range 4 {
				n = n.Parent()
			}
			if isSet(n) {
				sets = append(sets, n)
			}
		}
		return true
	})
	return sets
}

func isSet(n syntax.Node) bool {
	return n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression"
}

// goBuild is one Go build whose arguments are all known.
type goBuild struct {
	*evaluator
	root     value
	rootExpr syntax.Node
	files    *fileSet
	commands []string // the directories in subPackages
	tags     []string
	cgoOff   bool // whether cgo may be off
	at       syntax.Range
	dir      string // of the root on disk, set by locate
}

// build reads the arguments in set.
func (e *evaluator) build(set syntax.Node) (*goBuild, bool) {
	outer := set
	for outer.Parent().Kind() == "parenthesized_expression" {
		outer = outer.Parent()
	}
	args := attrset.Of(set)
	if args.Incomplete || outer.Parent().ChildByFieldName("operator").Text() == "//" {
		return nil, false // there may be more arguments
	}
	b := &goBuild{evaluator: e}
	if !b.environment(args) || !b.packages(args) {
		return nil, false
	}
	src, ok := e.argument(args, "src")
	if !ok {
		return nil, false
	}
	function, given, ok := syntax.Application(src)
	if name, isLib := e.file.LibPath(function); !ok || !isLib || !slices.Equal(name, []string{"fileset", "toSource"}) {
		return nil, false
	}
	if given, _, ok = e.follow(given); !ok {
		return nil, false
	}
	source := attrset.Of(given)
	if source == nil || source.Incomplete {
		return nil, false
	}
	root, _ := source.Lookup([]string{"root"})
	fileset, _ := source.Lookup([]string{"fileset"})
	if b.rootExpr, ok = expression(root); !ok {
		return nil, false
	}
	files, ok := expression(fileset)
	if !ok {
		return nil, false
	}
	if b.root, ok = e.value(b.rootExpr, nil); !ok || b.root.text != "" && b.root.name != nil {
		return nil, false
	}
	if b.files, ok = e.fileset(files, nil); !ok {
		return nil, false
	}
	b.at = fileset.Defs[0].Name.Range()
	if !e.list.IsZero() {
		b.at = e.opening()
	}
	return b, true
}

// opening returns the range of the main list's bracket, with the function in front of
// it when that is on the same line.
func (e *evaluator) opening() syntax.Range {
	start, end := e.list, e.list.StartByte()+1
	if function, _, ok := syntax.Application(e.list.Parent()); ok && function.StartByte() < start.StartByte() &&
		function.Range().Start.Line == start.Range().Start.Line {
		start = function
	}
	return syntax.Range{Start: start.Range().Start, End: e.tree.PositionAt(end)}
}

// expression returns the value of attr, or the name when attr is in a plain inherit.
func expression(attr *attrset.Attr) (syntax.Node, bool) {
	if attr == nil || len(attr.Defs) != 1 {
		return syntax.Node{}, false
	}
	def := attr.Defs[0]
	if def.Entry.Kind() == "inherit" {
		for _, name := range def.Entry.ChildByFieldName("attrs").NamedChildren() {
			if name.Kind() == "identifier" && name.Text() == attr.Name {
				return name, true
			}
		}
		return syntax.Node{}, false
	}
	return def.Value, !def.Value.IsZero()
}

// argument returns the expression that defines an argument.
func (e *evaluator) argument(args *attrset.Set, path ...string) (syntax.Node, bool) {
	attr, rest := args.Lookup(path)
	n, ok := expression(attr)
	if !ok || len(rest) > 0 {
		return syntax.Node{}, false
	}
	n, parameter, ok := e.follow(n)
	return n, ok && parameter == nil
}

// words returns the strings in an argument that is a list of them. The answer is empty
// for an argument that is not there.
func (e *evaluator) words(args *attrset.Set, name string) (words []string, ok bool) {
	if attr, _ := args.Lookup([]string{name}); attr == nil {
		return nil, true
	}
	list, ok := e.argument(args, name)
	if !ok || list.Kind() != "list_expression" {
		return nil, false
	}
	for _, element := range list.NamedChildren() {
		word, ok := syntax.StaticName(element)
		if !ok || element.Kind() != "string_expression" {
			return nil, false
		}
		words = append(words, word)
	}
	return words, true
}

// environment reads what decides which files go compiles.
func (b *goBuild) environment(args *attrset.Set) (ok bool) {
	env, _ := args.Lookup([]string{"env"})
	sets := []*attrset.Set{args}
	if env != nil {
		if env.Set == nil || env.Set.Incomplete {
			return false
		}
		sets = append(sets, env.Set)
	}
	for _, set := range sets {
		for _, name := range unreadable {
			if attr, _ := set.Lookup([]string{name}); attr != nil {
				return false
			}
		}
		for _, name := range []string{"GOFLAGS", "buildFlags"} {
			flags, ok := b.words(set, name)
			if !ok || slices.ContainsFunc(flags, func(flag string) bool { return strings.Contains(flag, "tags") }) {
				return false
			}
		}
		if attr, _ := set.Lookup([]string{"CGO_ENABLED"}); attr != nil {
			b.cgoOff = true
		}
	}
	b.tags, ok = b.words(args, "tags")
	return ok
}

// packages reads subPackages.
func (b *goBuild) packages(args *attrset.Set) bool {
	names, ok := b.words(args, "subPackages")
	for _, name := range names {
		dir := path.Clean(name)
		if name == "" || path.IsAbs(name) || dir == ".." || strings.HasPrefix(dir, "../") || strings.Contains(name, "...") {
			return false
		}
		b.commands = append(b.commands, dir)
	}
	return ok && len(names) > 0
}

func (b *goBuild) path(rel string) string { return filepath.Join(b.dir, filepath.FromSlash(rel)) }

// locate finds the root on disk. A parameter is the directory above the file that has a
// go.mod and every listed path, if there is only one.
func (b *goBuild) locate(limit string, disk Disk) bool {
	if b.root.name == nil {
		return b.fits(filepath.Clean(b.root.text), disk)
	}
	if limit == "" || !slices.ContainsFunc(b.files.leaves(nil), func(v value) bool {
		return v.name == b.root.name && path.Clean(v.text) == "/go.mod"
	}) {
		return false
	}
	found := ""
	for dir := b.evaluator.dir; ; dir = filepath.Dir(dir) {
		if _, inside := below(limit, dir); !inside {
			break
		}
		if b.fits(dir, disk) {
			if found != "" {
				return false // only the caller knows which one it passes
			}
			found = dir
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	b.dir = found
	return found != "" && b.fits(found, disk)
}

// fits reports whether the root can be dir, and places the listed paths there if so.
func (b *goBuild) fits(dir string, disk Disk) bool {
	b.dir = dir
	exists := func(rel string) bool {
		_, err := disk.Stat(b.path(rel))
		return err == nil
	}
	if !exists("go.mod") || !b.files.place(b, exists) {
		return false
	}
	return !slices.ContainsFunc(b.commands, func(rel string) bool { return !exists(rel) })
}

// below returns path relative to dir, with forward slashes, if it is dir or in it.
func below(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	rel = filepath.ToSlash(rel)
	return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}
