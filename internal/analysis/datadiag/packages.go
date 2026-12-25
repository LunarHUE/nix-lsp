package datadiag

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// minPackageAttrLen is the shortest attr the unknown-package check will consider.
// A shorter name is one typing mistake away from too many real ones.
const minPackageAttrLen = 4

const digits = "0123456789"

// PackageDiagnostics reports `pkgs.<attr>` selects whose name nixpkgs does not
// have. It scans every static select chain whose base is exactly the identifier
// `pkgs` and flags a name only when all of these hold: the data describes the
// project's nixpkgs, the name is neither in the data nor in the list of known
// top-level names, and a package one typing mistake away exists. A longer path such as
// pkgs.python3Packages.foo is never flagged, because no complete list of nested
// names exists. A nil tree yields none.
//
// load returns the packages data, or nil without any. It is only called for a file
// that has a name outside the list, so that other files do not load the data.
//
// The code around a select may show that the name is real or may be missing: a test
// for it, or a definition of the same name in the file, keeps the check quiet.
//
// Bare names supplied by an enclosing `with pkgs;` are not diagnosed: such a name
// may resolve to any in-scope binding.
func PackageDiagnostics(tree *syntax.Tree, load func() *dataset.Snapshot[*packages.Index]) []Diagnostic {
	if tree == nil {
		return nil
	}

	var findings []diag.Finding
	var defined map[string]bool
	tree.Walk(func(node syntax.Node) bool {
		if node.Kind() != "select_expression" {
			return true
		}
		base := node.ChildByFieldName("expression")
		if base.Kind() != "variable_expression" || base.Text() != "pkgs" {
			return true
		}
		attrpath := selectAttrpath(node)
		if attrpath.IsZero() {
			return true
		}
		segs, _, ok := attrpathSegments(attrpath)
		if !ok || len(segs) != 1 || len(segs[0]) < minPackageAttrLen || packages.Known(segs[0]) {
			return true
		}
		data := load()
		if data == nil || !data.ID.Exact || !data.Index.Misspelled(segs[0]) {
			return true
		}
		suggestions := packageSuggestions(data.Index, segs[0])
		if len(suggestions) == 0 {
			// A name this far from anything real is more likely a package from an
			// overlay than a typo.
			return true
		}
		if defined == nil {
			defined = definedNames(tree)
		}
		if defined[segs[0]] {
			return true
		}
		findings = append(findings, diag.New(attrpath.Range(), syntax.SeverityWarning, CodeUnknownPackage,
			"unknown package: pkgs."+segs[0]+" (did you mean "+suggestions[0]+"?)", quoteNames(suggestions)...))
		return true
	})
	return publish(tree, findings)
}

// definedNames returns the last name of every binding in the file. An overlay, or a
// package set handed to one, binds the packages it adds.
func definedNames(tree *syntax.Tree) map[string]bool {
	names := map[string]bool{}
	tree.Walk(func(node syntax.Node) bool {
		if node.Kind() == "binding" {
			if segs := node.ChildByFieldName("attrpath").NamedChildren(); len(segs) > 0 {
				if name, ok := segmentText(segs[len(segs)-1]); ok {
					names[name] = true
				}
			}
		}
		return true
	})
	return names
}

// packageSuggestions returns up to maxSuggestions top-level names one typing
// mistake away from name that share its first two characters. Two names that differ
// by a digit at the end are two versions, as in hello and hello2.
func packageSuggestions(index *packages.Index, name string) []string {
	children, _ := index.Children(nil, name[:2], index.Len())
	names := make([]string, len(children))
	for i, c := range children {
		names[i] = c.Name
	}
	names = slices.DeleteFunc(editdist.Nearest(name, names), func(near string) bool {
		return len(near) < minPackageAttrLen ||
			len(near) != len(name) && strings.TrimRight(near, digits) == strings.TrimRight(name, digits)
	})
	return names[:min(len(names), maxSuggestions)]
}

// selectAttrpath returns the attrpath (the selection) of a select_expression,
// which sits alongside the base expression as a named child.
func selectAttrpath(node syntax.Node) syntax.Node {
	for _, child := range node.NamedChildren() {
		if child.Kind() == "attrpath" {
			return child
		}
	}
	return syntax.Node{}
}
