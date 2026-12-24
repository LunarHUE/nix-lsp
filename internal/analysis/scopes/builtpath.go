package scopes

import (
	"path"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// builtpath.go reads paths that the code puts together, such as `root + "/lib/a.nix"`.

// BuiltPath is the part of such a path that a string spells: "/lib/a.nix" in
// `root + "/lib/a.nix"` and in `"${root}/lib/a.nix"`.
type BuiltPath struct {
	// Base is where the text starts, and Path is where it leads. They have slashes, and
	// are relative to the folder of the file unless they are absolute.
	Base, Path string
	Text       string
	Range      syntax.Range
}

// BuiltPathAt returns the path that the string text at offset spells the end of.
func (f *File) BuiltPathAt(tree *syntax.Tree, offset int) (built BuiltPath, ok bool) {
	tree.Walk(func(n syntax.Node) bool {
		if offset < n.StartByte() || n.EndByte() < offset {
			return false
		}
		if n.Kind() == "string_fragment" {
			built, ok = f.builtPath(tree, n)
			ok = ok && offset <= n.StartByte()+len(built.Text)
		}
		return !ok
	})
	return built, ok
}

// BuiltPaths returns all of them in order.
func (f *File) BuiltPaths(tree *syntax.Tree) (paths []BuiltPath) {
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() == "string_fragment" {
			if built, ok := f.builtPath(tree, n); ok {
				paths = append(paths, built)
			}
		}
		return true
	})
	return paths
}

func (f *File) builtPath(tree *syntax.Tree, fragment syntax.Node) (BuiltPath, bool) {
	text := fragment.Text()
	if !strings.HasPrefix(text, "/") {
		return BuiltPath{}, false
	}
	outer := fragment.Parent()
	if k := outer.Kind(); k != "string_expression" && k != "indented_string_expression" {
		return BuiltPath{}, false
	}
	parts := outer.NamedChildrenWithComments()
	var base syntax.Node
	if len(parts) == 1 {
		var ok bool
		if base, ok = addedTo(outer, text); !ok || strings.Contains(text, "\n") {
			return BuiltPath{}, false
		}
	} else {
		i := 0
		for parts[i] != fragment {
			i++
		}
		if i == 0 || parts[i-1].Kind() != "interpolation" {
			return BuiltPath{}, false
		}
		base = parts[i-1].ChildByFieldName("expression")
		var ends bool
		if text, ends = pathStartOf(text); !ends && i+1 < len(parts) {
			return BuiltPath{}, false // the next value or escape goes on with the name
		}
		// The value is a copy in the store, with nothing around it.
		if text == "" || strings.Contains(text+"/", "/../") {
			return BuiltPath{}, false
		}
	}
	w := newWalker(f)
	w.paths = true
	o := w.finish(w.origin(base))
	if o.Kind != OriginPath {
		return BuiltPath{}, false
	}
	start := fragment.StartByte()
	return BuiltPath{
		Base:  o.Path,
		Path:  path.Join(o.Path, text),
		Text:  text,
		Range: syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(start + len(text))},
	}, true
}

// pathStartOf returns the path that text starts with, or "" if that is not clear, as for
// a pattern. ends reports that text has something after it.
func pathStartOf(text string) (start string, ends bool) {
	end := strings.IndexFunc(text, func(r rune) bool { return r > 127 || r != '/' && !isPathByte(byte(r)) })
	switch {
	case end < 0:
		return text, false
	case strings.IndexByte(" \t\n\"');,:&|<>]", text[end]) < 0:
		return "", true
	}
	return text[:end], true
}

// addedTo returns the left side of the sum that text is added to. It is not ok if what
// follows in the sum goes on with the last name in text.
func addedTo(expr syntax.Node, text string) (left syntax.Node, ok bool) {
	for expr.Parent().Kind() == "parenthesized_expression" {
		expr = expr.Parent()
	}
	sum := expr.Parent()
	if !isSum(sum) || sum.ChildByFieldName("right") != expr {
		return left, false
	}
	left = sum.ChildByFieldName("left")
	for sum.Parent().Kind() == "parenthesized_expression" {
		sum = sum.Parent()
	}
	next := sum.Parent()
	if !isSum(next) || next.ChildByFieldName("left") != sum || strings.HasSuffix(text, "/") {
		return left, true
	}
	return left, strings.HasPrefix(strings.TrimLeft(syntax.Unwrap(next.ChildByFieldName("right")).Text(), `"'`), "/")
}

func isSum(n syntax.Node) bool {
	return n.Kind() == "binary_expression" && n.ChildByFieldName("operator").Text() == "+"
}

// sum returns the path that `left + "/right"` is.
func (w *originWalker) sum(expr syntax.Node) Origin {
	text, ok := syntax.StaticName(syntax.Unwrap(expr.ChildByFieldName("right")))
	if !ok || !strings.HasPrefix(text, "/") {
		return Origin{}
	}
	o := w.settled(w.origin(expr.ChildByFieldName("left")))
	if o.Kind != OriginPath {
		return Origin{}
	}
	return Origin{Kind: OriginPath, Path: path.Join(o.Path, text)}
}

func (w *originWalker) literal(expr syntax.Node) Origin {
	text := expr.Text()
	if strings.Contains(text, "${") {
		return Origin{}
	}
	return Origin{Kind: OriginPath, Path: path.Clean(text)}
}
