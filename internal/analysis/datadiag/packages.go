package datadiag

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// minPackageAttrLen is the shortest attr the unknown-package check will consider.
// A one- or two-character attr is too ambiguous to correct safely, so it stays
// silent.
const minPackageAttrLen = 3

// PackageDiagnostics reports `pkgs.<attr>` selects whose name nixpkgs does not
// have. It scans every static select chain whose base is exactly the identifier
// `pkgs` and flags a name only when all of these hold: the data describes the
// project's nixpkgs, the name is neither in the data nor in the list of known
// top-level names, and a package with a similar name exists. A longer path such as
// pkgs.python3Packages.foo is never flagged, because no complete list of nested
// names exists. A nil tree yields none.
//
// load returns the packages data, or nil without any. It is only called for a file
// that has a name outside the list, so that other files do not load the data.
//
// Bare names supplied by an enclosing `with pkgs;` are not diagnosed: such a name
// may resolve to any in-scope binding.
func PackageDiagnostics(tree *syntax.Tree, load func() *dataset.Snapshot[*packages.Index]) []Diagnostic {
	if tree == nil {
		return nil
	}

	var out []Diagnostic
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
		out = append(out, Diagnostic{
			Diagnostic: syntax.Diagnostic{
				Message:  "unknown package: pkgs." + segs[0] + " (did you mean " + suggestions[0] + "?)",
				Range:    attrpath.Range(),
				Code:     CodeUnknownPackage,
				Severity: syntax.SeverityWarning,
			},
			Suggestions: quoteNames(suggestions),
		})
		return true
	})
	sortByRange(out)
	return out
}

// packageSuggestions returns up to maxSuggestions top-level names within
// maxDistance edits of name that share its first two characters.
func packageSuggestions(index *packages.Index, name string) []string {
	children, _ := index.Children(nil, name[:2], index.Len())
	names := make([]string, len(children))
	for i, c := range children {
		names[i] = c.Name
	}
	return suggest(name, names)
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
