package fetchers

import (
	"bytes"
	"path"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeOutdatedHash is on a hash that did not change along with its lock file.
const CodeOutdatedHash = "outdated-hash"

// LockedHash is a hash of the dependencies that a lock file in the workspace lists.
type LockedHash struct {
	HashField
	// Src is the relative path the package is built from, "" when only the place of
	// the Nix file hints at it. One without any src gets no answer, since it may
	// override a package from elsewhere.
	Src string
	// Sub is where below the source the lock file is, "." for the top.
	Sub string
}

// Text returns the hash as it is written.
func (h HashField) Text() string { return h.value }

// LockedHashes returns the vendorHash, npmDepsHash and cargoHash values that are plain
// hashes and whose lock file may be in the workspace.
func LockedHashes(tree *syntax.Tree, file *scopes.File) []LockedHash {
	if tree == nil || file == nil {
		return nil
	}
	// Most files have none, and a search in the text is much cheaper than a walk.
	content := tree.Content()
	if !bytes.Contains(content, []byte("vendorHash")) && !bytes.Contains(content, []byte("npmDepsHash")) && !bytes.Contains(content, []byte("cargoHash")) {
		return nil
	}
	var found []LockedHash
	tree.Walk(func(n syntax.Node) bool {
		b, ok := syntax.AsBinding(n)
		if !ok {
			return true
		}
		names, ok := syntax.StaticPath(b.AttrPath())
		if !ok || len(names) != 1 || names[0] != "vendorHash" && names[0] != "npmDepsHash" && names[0] != "cargoHash" {
			return true
		}
		// One in a let does not tell which package it is for.
		set := n.Parent().Parent()
		h := LockedHash{}
		h.HashField, ok = hashField(names[0], b.Expression())
		if !ok || !isSet(set) {
			return true
		}
		if _, _, _, ok := parseDigest(h.Algo, h.value); !ok {
			return true
		}
		e := &evaluator{tree: tree, file: file}
		if h.Src, ok = e.source(set); !ok {
			return true
		}
		if h.Sub, ok = e.lockDir(set); ok {
			found = append(found, h)
		}
		return true
	})
	return found
}

// source returns the `src` of set if it is a relative path, and "" if it only may be a
// part of the workspace. ok is false if it is not, or if nobody can tell where it is.
func (e *evaluator) source(set syntax.Node) (literal string, ok bool) {
	src, ok := e.member(set, "src")
	if !ok {
		return "", false
	}
	if value, ok := e.resolve(src); ok {
		src = value
	}
	switch src = unparen(src); src.Kind() {
	case "path_expression":
		text := src.Text()
		// More than one fragment means interpolation.
		return text, len(src.NamedChildren()) == 1 && (strings.HasPrefix(text, "./") || strings.HasPrefix(text, "../"))
	case "hpath_expression", "spath_expression":
		return "", false
	}
	return "", !e.isFetched(src, map[int]bool{})
}

// isFetched reports whether n mentions a fetcher or a flake input, itself or through a
// name that the file defines. It goes by the names, so it may say yes too often.
func (e *evaluator) isFetched(n syntax.Node, seen map[int]bool) bool {
	if strings.HasPrefix(lastName(n), "fetch") {
		return true
	}
	if s, ok := syntax.AsSelectExpr(n); ok && lastName(s.ChildByFieldName("expression")) == "inputs" {
		path, ok := syntax.StaticPath(s.ChildByFieldName("attrpath"))
		return !ok || path[0] != "self"
	}
	if n.Kind() == "variable_expression" {
		value, ok := e.variable(n.Range().Start)
		if !ok || seen[value.StartByte()] {
			return false
		}
		seen[value.StartByte()] = true
		return e.isFetched(value, seen)
	}
	for _, child := range n.NamedChildren() {
		if e.isFetched(child, seen) {
			return true
		}
	}
	return false
}

// lockDir returns where below its source the package that set describes has its lock
// file. ok is false if an attribute that says so is not a plain string.
func (e *evaluator) lockDir(set syntax.Node) (dir string, ok bool) {
	dir = "."
	if root, has, ok := e.plain(set, "sourceRoot"); !ok {
		return "", false
	} else if has && root != "" {
		// It starts with the name of the unpacked source, which is not in the workspace.
		first, rest, _ := strings.Cut(path.Clean(root), "/")
		if first == "" || first == "." || first == ".." {
			return "", false
		}
		dir = path.Clean(rest)
	}
	// Each builder reads one of these.
	for _, name := range []string{"modRoot", "npmRoot", "cargoRoot"} {
		root, _, ok := e.plain(set, name)
		if !ok || strings.HasPrefix(root, "/") {
			return "", false
		}
		dir = path.Join(dir, root)
	}
	return dir, dir != ".." && !strings.HasPrefix(dir, "../")
}

// plain returns the string that set gives name. has is false if set does not have the
// name, and ok if it has something else.
func (e *evaluator) plain(set syntax.Node, name string) (text string, has, ok bool) {
	for _, entry := range set.Entries() {
		names := syntax.AttrPathOf(entry.ChildByFieldName("attrs"))
		if b, ok := syntax.AsBinding(entry); ok {
			names = syntax.AttrPathOf(b.AttrPath())[:1]
		}
		for _, attr := range names {
			if text, _ := attr.Static(); text == name {
				has = true
			}
		}
	}
	if !has {
		return "", false, true
	}
	value, ok := e.member(set, name)
	if value = unparen(value); !ok || value.Kind() != "string_expression" {
		return "", true, false
	}
	text, ok = syntax.StaticName(value)
	return text, true, ok
}
