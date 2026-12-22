package nixpkgs

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Option returns where the option with the given path is declared. The options
// data names the files, relative to nixpkgs, and spells the path: both come from
// an options.Doc, as Loc and Declarations. Several modules can declare one option,
// and those that only add to its type come last. When no file has a binding for
// the option, as for one that a function generates, the answer is the first file.
func (s *Source) Option(loc, declarations []string) (file string, r syntax.Range, ok bool) {
	bound := false
	for _, name := range declarations {
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			continue // a URL or a module outside nixpkgs
		}
		found, src, readable := s.read(name)
		if !readable {
			continue
		}
		if tree, err := syntax.Parse(src); err == nil {
			if binding, ok := Declaration(tree, loc); ok {
				at := binding.ChildByFieldName("attrpath").Range()
				if !onlyAdds(binding) {
					return found, at, true
				}
				if !bound {
					file, r, bound = found, at, true
				}
			}
		}
		if file == "" {
			file = found
		}
	}
	return file, r, file != ""
}

// onlyAdds reports whether an option's binding gives it a type and does not
// describe it. A module does so to add options to another module's submodule.
func onlyAdds(binding syntax.Node) bool {
	_, argument, _ := syntax.Application(binding.ChildByFieldName("expression"))
	typed := false
	for _, entry := range argument.Entries() {
		switch path, _ := syntax.StaticPath(entry.ChildByFieldName("attrpath")); strings.Join(path, ".") {
		case "type":
			typed = true
		case "description":
			return false
		}
	}
	return typed
}

// Declaration finds the binding that declares loc in a module. Its names after the last
// `options` must be the end of loc: all of it for a module's own option, and the
// rest for one in a submodule. The binding that spells out most of loc there wins,
// then the one with the most names from loc around it, then the first.
func Declaration(tree *syntax.Tree, loc []string) (best syntax.Node, ok bool) {
	var most [2]int
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "binding" {
			return true
		}
		last := n.ChildByFieldName("attrpath")
		segments := last.NamedChildren()
		if len(segments) == 0 || len(loc) == 0 || !matches(segments[len(segments)-1], loc[len(loc)-1]) {
			return true
		}
		names := enclosing(n)
		isOptions := func(name syntax.Node) bool {
			text, _ := syntax.StaticName(name)
			return text == "options"
		}
		first := slices.IndexFunc(names, isOptions)
		if first < 0 {
			return true
		}
		start := len(names)
		for !isOptions(names[start-1]) {
			start--
		}
		declared, outer := names[start:], names[first:start]
		if len(declared) == 0 || len(declared) > len(loc) ||
			!slices.EqualFunc(declared, loc[len(loc)-len(declared):], matches) ||
			!leadsTo(outer, loc) {
			return true
		}
		score := [2]int{common(declared, loc), common(names, loc)}
		if slices.Compare(score[:], most[:]) > 0 {
			most, best, ok = score, n, true
		}
		return true
	})
	return best, ok
}

// leadsTo reports whether loc has the names of the option that a submodule is the
// type of, so that `a.port` does not lead to the port of the submodule in `a.b`.
func leadsTo(outer []syntax.Node, loc []string) bool {
	outer = slices.DeleteFunc(slices.Clone(outer), func(name syntax.Node) bool {
		text, ok := syntax.StaticName(name)
		return !ok || text == "options" || text == "type"
	})
	return common(outer, loc) == len(outer)
}

// enclosing returns the names of n and of the bindings around it, outermost first.
func enclosing(n syntax.Node) []syntax.Node {
	var names []syntax.Node
	for ; !n.IsZero(); n = n.Parent() {
		if n.Kind() == "binding" {
			names = slices.Concat(n.ChildByFieldName("attrpath").NamedChildren(), names)
		}
	}
	return names
}

// matches reports whether an attribute name can stand for a segment of an option
// path. A computed name stands for any.
func matches(name syntax.Node, segment string) bool {
	text, ok := syntax.StaticName(name)
	return !ok || text == segment
}

// common counts the names that occur in loc, in order. A computed name proves
// nothing and does not count.
func common(names []syntax.Node, loc []string) int {
	count := 0
	for _, name := range names {
		text, ok := syntax.StaticName(name)
		if i := slices.Index(loc, text); ok && i >= 0 {
			loc = loc[i+1:]
			count++
		}
	}
	return count
}
