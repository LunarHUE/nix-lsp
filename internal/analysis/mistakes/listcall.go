package mistakes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// callNames are package functions people call inside a list of packages. The
// value of each is a function, which such a list can never hold.
var callNames = map[string]bool{
	"withPackages": true, "override": true, "overrideAttrs": true, "overridePythonAttrs": true, "callPackage": true,
}

// listCall reports `[ python3.withPackages (ps: [ ]) ]`, where a missing pair of
// parentheses makes the function and its argument two list items.
func (c *checker) listCall(list syntax.Node) {
	elements := list.NamedChildren()
	c.steps += len(elements)
	var calls [][2]syntax.Node // first and last node of each
	for i := 0; i+1 < len(elements); i++ {
		if elements[i].Kind() != "select_expression" {
			continue
		}
		name := lastName(elements[i])
		if !callNames[name] {
			continue
		}
		last := i + 1
		if name == "callPackage" {
			// callPackage takes a package file or function, then a set.
			if kind := elements[last].Kind(); kind != "path_expression" && !isLambda(elements[last]) {
				continue
			}
			if last++; last == len(elements) || !isAttrset(elements[last]) {
				continue
			}
		} else if !isLambda(elements[last]) && !isAttrset(elements[last]) {
			continue
		}
		calls = append(calls, [2]syntax.Node{elements[i], elements[last]})
		i = last
	}
	if len(calls) == 0 || list.HasError() || !c.holdsPackages(list) {
		return
	}
	for _, call := range calls {
		name := lastName(call[0])
		c.report(syntax.Range{Start: call[0].Range().Start, End: call[1].Range().End}, CodeListCallNeedsParens,
			"Nix reads `"+name+"` and what follows it as separate list items. Put parentheses around the whole call.",
			syntax.SeverityError, "Add parentheses around the call", []edit.Edit{
				{Start: call[0].StartByte(), End: call[0].StartByte(), Text: "("},
				{Start: call[1].EndByte(), End: call[1].EndByte(), Text: ")"},
			})
	}
}

func isLambda(n syntax.Node) bool {
	return n.Kind() == "parenthesized_expression" && syntax.Unwrap(n).Kind() == "function_expression"
}

// holdsPackages reports whether list is the value of an option that takes a list
// of packages.
func (c *checker) holdsPackages(list syntax.Node) bool {
	path, ok := c.path(list)
	if !ok {
		return false
	}
	if path[0] == "config" {
		path = path[1:]
	}
	// The NixOS options data does not have this home-manager option.
	if slices.Equal(path, []string{"home", "packages"}) {
		return true
	}
	if c.options.Data == nil || len(path) == 0 {
		return false
	}
	typ, ok := c.options.Data.Type(path)
	if !ok {
		return false
	}
	switch typ {
	case "null or (list of package)", "list of (package or string)", "list of (string or package)":
		return true
	}
	// Some types add a remark, such as "list of package with provided sessions".
	return typ == "list of package" || strings.HasPrefix(typ, "list of package ")
}
