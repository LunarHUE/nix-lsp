// Package imports extracts and resolves simple Nix import edges from the CST.
package imports

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// Edge is a resolved or unresolved import-like path reference.
type Edge struct {
	SourcePath string
	Literal    string
	Range      syntax.Range
	TargetPath string
	TargetURI  string
	Exists     bool
	GitTracked bool
	// ViaDefault reports that the literal named an existing directory and the
	// target was resolved to that directory's default.nix.
	ViaDefault bool
}

// Ref is a static relative path literal as written in a source file.
type Ref struct {
	Literal string
	Range   syntax.Range
}

// Existence says whether a target is on disk. The zero value makes no claim.
type Existence uint8

const (
	ExistenceUnknown Existence = iota
	Missing
	Present
)

// GitStatus says whether the workspace repository tracks a target. The zero
// value makes no claim: there is no repository, git could not be read, or the
// target belongs to another repository.
type GitStatus uint8

const (
	GitUnknown GitStatus = iota
	Tracked
	Untracked
)

// Target is what a Ref points at on disk.
type Target struct {
	// Path is the file a directory literal resolves to when the directory has a
	// default.nix, and the literal joined to its base directory otherwise.
	Path   string
	Exists Existence
	Git    GitStatus
	// ViaDefault reports that the literal named a directory and Path is that
	// directory's default.nix.
	ViaDefault bool
}

// Import is a Ref with its Target.
type Import struct {
	Ref
	Target
}

// Refs returns the paths tree imports: the argument of import and callPackage,
// and the elements of an imports list. It never reads the disk.
func Refs(tree *syntax.Tree) []Ref {
	var refs []Ref
	add := func(node syntax.Node) {
		if ref, ok := refFor(unwrapParenthesized(node)); ok {
			refs = append(refs, ref)
		}
	}
	walk(tree, func(node syntax.Node) {
		if apply, ok := syntax.AsApply(node); ok {
			function := apply.Function()
			if function.Text() == "import" || isCallPackageFunction(function) {
				add(apply.Argument())
			}
		}
		if binding, ok := syntax.AsBinding(node); ok && binding.AttrPath().Text() == "imports" {
			if list, ok := syntax.AsList(unwrapParenthesized(binding.Expression())); ok {
				for _, element := range list.Elements() {
					add(element)
				}
			}
		}
	})
	return refs
}

// AllRefs returns every static relative path literal in tree, whatever
// expression it appears in. Go-to-definition and hover use it. Interpolated
// paths and paths inside strings are skipped, as in Refs.
func AllRefs(tree *syntax.Tree) []Ref {
	var refs []Ref
	walk(tree, func(node syntax.Node) {
		if ref, ok := refFor(node); ok {
			refs = append(refs, ref)
		}
	})
	return refs
}

func walk(tree *syntax.Tree, visit func(syntax.Node)) {
	if tree == nil {
		return
	}
	tree.Walk(func(node syntax.Node) bool {
		visit(node)
		return true
	})
}

func refFor(node syntax.Node) (Ref, bool) {
	path, ok := syntax.AsPathLiteral(node)
	if !ok || !isStaticRelativePath(path) || isInsideString(path.Node) {
		return Ref{}, false
	}
	return Ref{Literal: path.Text(), Range: path.Range()}, true
}

// Analyze resolves Refs(tree) relative to sourcePath.
func Analyze(sourcePath string, tree *syntax.Tree, tracked map[string]bool) ([]Edge, error) {
	return edges(sourcePath, Refs(tree), tracked)
}

// AnalyzeAllPaths resolves AllRefs(tree) relative to sourcePath.
func AnalyzeAllPaths(sourcePath string, tree *syntax.Tree, tracked map[string]bool) ([]Edge, error) {
	return edges(sourcePath, AllRefs(tree), tracked)
}

func edges(sourcePath string, refs []Ref, tracked map[string]bool) ([]Edge, error) {
	source, err := vfs.NormalizePath(sourcePath)
	if err != nil {
		return nil, err
	}
	var edges []Edge
	for _, ref := range refs {
		edge := Edge{SourcePath: source, Literal: ref.Literal, Range: ref.Range}
		target := filepath.Join(filepath.Dir(source), filepath.FromSlash(ref.Literal))
		edge.TargetPath, edge.Exists, edge.ViaDefault = resolveImportTarget(target)
		if edge.Exists {
			if edge.TargetURI, err = vfs.PathToURI(edge.TargetPath); err != nil {
				return nil, err
			}
			edge.GitTracked = tracked[edge.TargetPath]
		}
		edges = append(edges, edge)
	}
	return edges, nil
}

// resolveImportTarget resolves path to a concrete file: a regular file is
// returned as-is; an existing directory resolves to its default.nix when one
// exists (viaDefault=true) and otherwise to the directory itself. A missing
// path is returned unchanged with exists=false.
func resolveImportTarget(path string) (resolved string, exists, viaDefault bool) {
	info, err := os.Stat(path)
	if err != nil {
		return path, false, false
	}
	if !info.IsDir() {
		return path, true, false
	}

	defaultPath := filepath.Join(path, "default.nix")
	if info, err := os.Stat(defaultPath); err == nil && !info.IsDir() {
		return defaultPath, true, true
	}
	return path, true, false
}

func unwrapParenthesized(node syntax.Node) syntax.Node {
	for node.Kind() == "parenthesized_expression" {
		next := node.ChildByFieldName("expression")
		if next.IsZero() {
			return node
		}
		node = next
	}
	return node
}

func isCallPackageFunction(node syntax.Node) bool {
	text := node.Text()
	return text == "callPackage" || strings.HasSuffix(text, ".callPackage")
}

func isInsideString(node syntax.Node) bool {
	for parent := node.Parent(); !parent.IsZero(); parent = parent.Parent() {
		switch parent.Kind() {
		case "string_expression", "indented_string_expression", "interpolation":
			return true
		}
	}
	return false
}

func isStaticRelativePath(path syntax.PathLiteral) bool {
	text := path.Text()
	if !(strings.HasPrefix(text, "./") || strings.HasPrefix(text, "../")) {
		return false
	}
	for _, child := range path.NamedChildren() {
		if child.Kind() == "interpolation" {
			return false
		}
	}
	return true
}
