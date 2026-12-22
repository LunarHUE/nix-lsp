package mistakes

import (
	"math"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// FileRefs returns the relative paths whose file Nix reads although nothing
// imports it: the argument of readFile, `src`, `source`, and the elements of
// `patches`. In a flake such a file must be tracked by git. A path the file also
// passes to pathExists is left out, since the code handles its absence.
//
// It looks at syntax only. The caller decides which paths are regular files that
// exist and are untracked. imports.AllRefs is no base for this, because it skips
// code inside strings, where readFile is common.
func FileRefs(tree *syntax.Tree) []imports.Ref {
	refs, _ := fileRefs(tree, 0, math.MaxInt)
	return refs
}

// FileRefsNear is FileRefs for the bytes from lo to hi. It returns every path in that
// range, and may return others. It reads the whole file only if there is one, since a
// pathExists anywhere can rule it out.
func FileRefsNear(tree *syntax.Tree, lo, hi int) []imports.Ref {
	if refs, _ := fileRefs(tree, lo, hi); len(refs) == 0 {
		return nil
	}
	return FileRefs(tree)
}

// fileRefs looks at the nodes that touch the bytes from lo to hi.
func fileRefs(tree *syntax.Tree, lo, hi int) (refs []imports.Ref, steps int) {
	if tree == nil {
		return nil, 0
	}
	tested := map[string]bool{}
	tree.WalkNear(lo, hi, func(n syntax.Node) bool {
		steps++
		if n.Kind() != "path_expression" {
			return true
		}
		text := n.Text()
		if n.HasError() || !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "../") ||
			len(n.NamedChildren()) != 1 { // more than one fragment means interpolation
			return true
		}
		value := n
		for value.Parent().Kind() == "parenthesized_expression" {
			steps++
			value = value.Parent()
		}
		if function, argument, ok := syntax.Application(value.Parent()); ok {
			if argument == value {
				switch lastName(parens(function)) {
				case "pathExists":
					tested[text] = true
				case "readFile":
					refs = append(refs, imports.Ref{Literal: text, Range: n.Range()})
				}
			}
			return true
		}
		name := "patches"
		if value.Parent().Kind() == "list_expression" {
			value = listValue(value.Parent(), &steps)
		} else {
			name = boundName(value)
			if name != "src" && name != "source" {
				return true
			}
		}
		if boundName(value) == name {
			refs = append(refs, imports.Ref{Literal: text, Range: n.Range()})
		}
		return true
	})
	kept := refs[:0]
	for _, ref := range refs {
		if !tested[ref.Literal] {
			kept = append(kept, ref)
		}
	}
	return kept, steps
}

// maxConcat bounds the climb from each list, which a long chain of `++` repeats
// for every operand.
const maxConcat = 16

// listValue climbs from a list through `++` and parentheses.
func listValue(n syntax.Node, steps *int) syntax.Node {
	for range maxConcat {
		*steps++
		parent := n.Parent()
		if parent.Kind() != "parenthesized_expression" && parent.ChildByFieldName("operator").Text() != "++" {
			break
		}
		n = parent
	}
	return n
}

// boundName returns the last name of the attribute whose value is n.
func boundName(n syntax.Node) string {
	binding := n.Parent()
	if binding.Kind() != "binding" || binding.ChildByFieldName("expression") != n {
		return ""
	}
	names := syntax.AttrPathOf(binding.ChildByFieldName("attrpath"))
	if len(names) == 0 {
		return ""
	}
	name, _ := names[len(names)-1].Static()
	return name
}
