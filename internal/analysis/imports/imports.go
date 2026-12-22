// Package imports finds the paths a Nix file imports and names what they can lead to.
package imports

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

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
	// Regular reports that the literal names a regular file. A symlink to one does
	// not count.
	Regular bool
	// Generated reports that Path is Missing but a build makes it from the template
	// next to it, as autoconf does from defs.nix.in.
	Generated bool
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
		if function, argument, ok := syntax.Application(node); ok {
			if function.Text() == "import" || isCallPackageFunction(function) {
				add(argument)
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

// RefAt returns the path of AllRefs that contains the byte at offset.
func RefAt(tree *syntax.Tree, offset int) (found Ref, ok bool) {
	tree.WalkNear(offset, offset, func(node syntax.Node) bool {
		if ok || isString(node) {
			return false
		}
		if ref, isRef := refFor(node); isRef && offset < node.EndByte() {
			found, ok = ref, true
		}
		return true
	})
	return found, ok
}

// RefOf returns the static relative path that node is, as in AllRefs.
func RefOf(node syntax.Node) (Ref, bool) {
	if isInsideString(node) {
		return Ref{}, false
	}
	return refFor(unwrapParenthesized(node))
}

// walk visits the nodes outside strings. Looking for a string around each path
// instead would climb the whole tree every time.
func walk(tree *syntax.Tree, visit func(syntax.Node)) {
	if tree == nil {
		return
	}
	tree.Walk(func(node syntax.Node) bool {
		if isString(node) {
			return false
		}
		visit(node)
		return true
	})
}

func refFor(node syntax.Node) (Ref, bool) {
	path, ok := syntax.AsPathLiteral(node)
	if !ok || !isStaticRelativePath(path) {
		return Ref{}, false
	}
	return Ref{Literal: path.Text(), Range: path.Range()}, true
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
		if isString(parent) {
			return true
		}
	}
	return false
}

// isString reports whether node is a string or an interpolation, which can also be
// in an attribute name.
func isString(node syntax.Node) bool {
	switch node.Kind() {
	case "string_expression", "indented_string_expression", "interpolation":
		return true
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
