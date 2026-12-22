package scopes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// attrnav.go holds pure CST helpers for resolving attribute selection into a
// concrete definition site (a binding attrpath, or an inherited name). Like the
// rest of this package these functions never touch the memo engine or the
// filesystem; they answer only from a single parsed tree. Anything ambiguous,
// dynamic, or unexpected yields ok=false so callers can fall through to a null
// result rather than risk a wrong jump.

// maxUnwrap bounds the wrapper-unwrapping loop so a pathological tree cannot
// spin forever. Real nesting is shallow; this is only a safety valve.
const maxUnwrap = 64

// ResolveAttrPath resolves a static attribute path against the file's top-level
// value. It returns the range of the definition the path names, or false if any
// segment is dynamic, the path is not found, or the value does not unwrap to an
// attribute set.
func ResolveAttrPath(tree *syntax.Tree, path []string) (syntax.Range, bool) {
	return ResolveInValue(tree.Body(), path)
}

// ResolveInValue is ResolveAttrPath for the value of a local binding.
func ResolveInValue(value syntax.Node, path []string) (syntax.Range, bool) {
	attrset, ok := unwrapToAttrset(value)
	if !ok || len(path) == 0 {
		return syntax.Range{}, false
	}
	return resolveInAttrset(attrset, path)
}

// resolveInAttrset resolves the remaining path against an attribute-set node. It
// prefers an exact static attrpath match (returning that attrpath's range),
// otherwise descends through the longest static attrpath that is a proper prefix
// of the path, whose value must itself unwrap to an attribute set. A single
// remaining segment may also match an `inherit` / `inherit (e)` entry, returning
// the inherited identifier's range.
func resolveInAttrset(attrset syntax.Node, path []string) (syntax.Range, bool) {
	set := childByKind(attrset, "binding_set")
	if set.IsZero() {
		return syntax.Range{}, false
	}

	var prefixValue syntax.Node
	prefixLen := 0
	for _, entry := range set.NamedChildren() {
		switch entry.Kind() {
		case "binding":
			attrpath := entry.ChildByFieldName("attrpath")
			segs, ok := syntax.StaticPath(attrpath)
			if !ok {
				continue
			}
			if slices.Equal(segs, path) {
				return attrpath.Range(), true
			}
			if len(segs) < len(path) && slices.Equal(segs, path[:len(segs)]) && len(segs) > prefixLen {
				prefixLen = len(segs)
				prefixValue = entry.ChildByFieldName("expression")
			}
		case "inherit", "inherit_from":
			if len(path) != 1 {
				continue
			}
			attrs := entry.ChildByFieldName("attrs")
			for _, attr := range attrs.NamedChildren() {
				if name, ok := syntax.StaticName(attr); ok && name == path[0] {
					return attr.Range(), true
				}
			}
		}
	}

	if prefixLen > 0 {
		inner, ok := unwrapToAttrset(prefixValue)
		if !ok {
			return syntax.Range{}, false
		}
		return resolveInAttrset(inner, path[prefixLen:])
	}
	return syntax.Range{}, false
}

// unwrapToAttrset strips wrappers and function bodies until it reaches an
// attribute set (plain or rec). Any other expression yields false.
func unwrapToAttrset(node syntax.Node) (syntax.Node, bool) {
	node = syntax.Unwrap(node)
	for node.Kind() == "function_expression" {
		node = syntax.Unwrap(node.ChildByFieldName("body"))
	}
	switch node.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		return node, true
	}
	return syntax.Node{}, false
}
