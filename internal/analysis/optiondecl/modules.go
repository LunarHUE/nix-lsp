package optiondecl

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// modules.go finds where a file has modules and helper functions.

// moduleNode is an expression whose value is a module, or a set that nests modules
// depth levels deep.
type moduleNode struct {
	node  syntax.Node
	depth int
}

// moduleLists are the attributes that hold a list of modules.
var moduleLists = map[string]bool{"modules": true, "sharedModules": true, "extraModules": true}

// moduleSets are the flake outputs that hold modules by name, with the names that come
// before a module. Only a flake has them, or a module of one.
var moduleSets = map[string]int{
	"nixosModules": 1, "darwinModules": 1, "homeModules": 1, "homeManagerModules": 1, "flakeModules": 1,
	"nixosModule": 0, "homeManagerModule": 0, "darwinModule": 0, "flakeModule": 0,
}

func moduleNodes(tree *syntax.Tree) []moduleNode {
	found := []moduleNode{{node: tree.Body()}}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "binding" {
			// Every module that evalModules gets is part of another configuration.
			f, _, ok := syntax.Application(n)
			return !ok || !takesOwnModules(f)
		}
		path := syntax.AttrPathOf(n.ChildByFieldName("attrpath"))
		value := n.ChildByFieldName("expression")
		if last, ok := path[max(len(path)-1, 0):].Static(); ok && moduleLists[last[0]] {
			for _, item := range listItems(value) {
				if item.Kind() != "path_expression" {
					found = append(found, moduleNode{node: item})
				}
			}
			if syntax.Unwrap(value).Kind() == "list_expression" {
				return true
			}
		}
		for i := range path {
			name, _ := path[i].Static()
			depth, ok := moduleSets[name]
			if name == "modules" && i > 0 {
				// flake.modules.<class>.<name>
				before, _ := path[i-1].Static()
				depth, ok = 2, before == "flake"
			}
			if after := len(path) - 1 - i; ok && after <= depth {
				found = append(found, moduleNode{value, depth - after})
				break
			}
		}
		return true
	})
	return found
}

func takesOwnModules(function syntax.Node) bool {
	function = syntax.Unwrap(function)
	name := function.Text()
	if function.Kind() == "select_expression" {
		names := function.ChildByFieldName("attrpath").NamedChildren()
		name, _ = syntax.StaticName(names[len(names)-1])
	}
	return slices.Contains([]string{"submodule", "submoduleWith", "evalModules", "deferredModuleWith"}, name)
}

// listItems returns the items of a list and of lists joined with ++.
func listItems(node syntax.Node) []syntax.Node {
	node = syntax.Unwrap(node)
	switch node.Kind() {
	case "list_expression":
		return node.NamedChildren()
	case "binary_expression":
		if node.ChildByFieldName("operator").Text() == "++" {
			return append(listItems(node.ChildByFieldName("left")), listItems(node.ChildByFieldName("right"))...)
		}
	}
	return nil
}

// Helpers returns the names of the functions in a file that may build options for
// other files, once for each definition. makers are the known functions that declare
// options. A function that only the file itself can see is left out, but one that
// others see may use it. If the file as a whole is such a function, file is what the
// path in an import of it ends with, as in `/mk-module`. An import counts as a
// function if makers has the end of its path.
func Helpers(src *Source, makers map[string]bool) (names []string, file string) {
	defined := helperNodes(src.Tree)
	uses := map[string]map[string]bool{}
	for name, nodes := range defined {
		uses[name] = map[string]bool{}
		for _, node := range nodes {
			if argument, ok := importArgument(node); ok {
				uses[name][importName(filepath.Join(filepath.Dir(src.Path), filepath.FromSlash(argument.Text())))] = true
				continue
			}
			maps.Copy(uses[name], returnedNames(node))
		}
	}
	known := maps.Clone(makers)
	for again := true; again; {
		again = false
		for name := range defined {
			if !known[name] && usesOne(uses[name], known) {
				known[name], again = true, true
			}
		}
	}
	exported := exportedNames(src.Tree, known)
	for name, nodes := range defined {
		if exported[name] && usesOne(uses[name], known) {
			names = append(names, slices.Repeat([]string{name}, len(nodes))...)
		}
	}
	slices.Sort(names)
	if isFunctionFile(src.Tree) {
		if usesOne(returnedNames(src.Tree.Root()), known) {
			file = importName(src.Path)
		}
	}
	return names, file
}

// importName returns a slash and the name of a file without .nix. For a default.nix
// that is the name of its directory.
func importName(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".nix")
	if name == "default" {
		name = filepath.Base(filepath.Dir(path))
	}
	return "/" + name
}

// isFunctionFile reports whether a file is a function that others call, and not a
// module. A module has to take any arguments, with `...`, and is not a function of
// more after that.
func isFunctionFile(tree *syntax.Tree) bool {
	root := syntax.Unwrap(tree.Root())
	if root.Kind() == "source_code" {
		root = syntax.Unwrap(root.ChildByFieldName("expression"))
	}
	if root.Kind() != "function_expression" {
		return false
	}
	return root.ChildByFieldName("formals").ChildByFieldName("ellipses").IsZero() ||
		syntax.Unwrap(root.ChildByFieldName("body")).Kind() == "function_expression"
}

func usesOne(uses, known map[string]bool) bool {
	for name := range uses {
		if known[name] {
			return true
		}
	}
	return false
}

// returned finds the names that the result of an expression comes from, which are a and b
// in `if c then a 1 else { x = lib.b; }`. What a function only works with does not count.
// If it did, every function that reads a setting would seem to declare it.
type returned struct {
	locals map[string]syntax.Node // the values of a let
	names  map[string]bool
}

func returnedNames(node syntax.Node) map[string]bool {
	r := returned{map[string]syntax.Node{}, map[string]bool{}}
	r.follow(node)
	return r.names
}

func (r returned) follow(node syntax.Node) {
	switch node.Kind() {
	case "parenthesized_expression":
		r.follow(node.ChildByFieldName("expression"))
	case "let_expression":
		for _, entry := range node.Entries() {
			if path, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath")); ok && len(path) == 1 {
				r.locals[path[0]] = entry.ChildByFieldName("expression")
			}
		}
		r.follow(node.ChildByFieldName("body"))
	case "source_code":
		r.follow(node.ChildByFieldName("expression"))
	case "function_expression", "with_expression", "assert_expression":
		r.follow(node.ChildByFieldName("body"))
	case "if_expression":
		r.follow(node.ChildByFieldName("consequence"))
		r.follow(node.ChildByFieldName("alternative"))
	case "binary_expression":
		if function, argument, ok := syntax.Application(node); ok {
			r.call(function, argument)
			return
		}
		r.follow(node.ChildByFieldName("left"))
		r.follow(node.ChildByFieldName("right"))
	case "apply_expression":
		r.call(node.ChildByFieldName("function"), node.ChildByFieldName("argument"))
	case "list_expression":
		for _, item := range node.NamedChildren() {
			r.follow(item)
		}
	case "variable_expression":
		r.name(node.Text())
	case "select_expression":
		if path := node.ChildByFieldName("attrpath").NamedChildren(); len(path) > 0 {
			if name, ok := syntax.StaticName(path[len(path)-1]); ok {
				r.names[name] = true
			}
		}
	case "attrset_expression", "rec_attrset_expression":
		r.set(node)
	}
}

// call follows the function and also the argument, for mkIf, map and the like.
func (r returned) call(function, argument syntax.Node) {
	if calledName(function) == "evalModules" {
		return // the result is a configuration
	}
	r.follow(function)
	r.follow(argument)
}

func (r returned) name(name string) {
	if r.names[name] {
		return
	}
	r.names[name] = true
	r.follow(r.locals[name])
}

func (r returned) set(node syntax.Node) {
	for _, entry := range node.Entries() {
		switch entry.Kind() {
		case "binding":
			// A function in a set counts for itself.
			if value := entry.ChildByFieldName("expression"); !isHelper(syntax.Unwrap(value)) {
				r.follow(value)
			}
		case "inherit":
			for _, attr := range entry.ChildByFieldName("attrs").NamedChildren() {
				if name, ok := syntax.StaticName(attr); ok {
					r.name(name)
				}
			}
		}
	}
}

// calledName returns the last name of the function in a call: f for `lib.f 1 2`.
func calledName(call syntax.Node) string {
	for call.Kind() == "apply_expression" {
		call = syntax.Unwrap(call.ChildByFieldName("function"))
	}
	if path := call.ChildByFieldName("attrpath").NamedChildren(); len(path) > 0 {
		name, _ := syntax.StaticName(path[len(path)-1])
		return name
	}
	return call.Text()
}

// exportedNames returns the names in the sets of a file, without those of a let. The
// sets given to a function that declares options have settings of the option, such as
// apply.
func exportedNames(tree *syntax.Tree, makers map[string]bool) map[string]bool {
	names := map[string]bool{}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() == "apply_expression" && makers[calledName(n)] {
			return false
		}
		if strings.HasSuffix(n.Kind(), "attrset_expression") {
			for _, entry := range n.Entries() {
				list := entry.ChildByFieldName("attrs").NamedChildren()
				if path := entry.ChildByFieldName("attrpath").NamedChildren(); len(path) > 0 {
					list = path[len(path)-1:]
				}
				for _, attr := range list {
					if name, ok := syntax.StaticName(attr); ok {
						names[name] = true
					}
				}
			}
		}
		return true
	})
	return names
}

// helperNodes returns the functions that a file gives a name, and the imports of other
// files, which may be functions.
func helperNodes(tree *syntax.Tree) map[string][]syntax.Node {
	found := map[string][]syntax.Node{}
	tree.Walk(func(n syntax.Node) bool {
		if n.Kind() != "binding" {
			return true
		}
		names := n.ChildByFieldName("attrpath").NamedChildren()
		if len(names) == 0 {
			return true
		}
		name, ok := syntax.StaticName(names[len(names)-1])
		switch name {
		case "lib", "pkgs", "config", "default", "outputs":
			ok = false // names with a meaning of their own
		}
		value := syntax.Unwrap(n.ChildByFieldName("expression"))
		if ok && (isHelper(value) || importsFile(value)) {
			found[name] = append(found[name], value)
		}
		return true
	})
	return found
}

// isHelper reports whether node is a function other than a module.
func isHelper(node syntax.Node) bool {
	if node.Kind() != "function_expression" {
		return false
	}
	for _, formal := range node.ChildByFieldName("formals").NamedChildren() {
		if formal.ChildByFieldName("name").Text() == "config" {
			return false
		}
	}
	return true
}

func importsFile(node syntax.Node) bool {
	argument, ok := importArgument(node)
	return ok && argument.Kind() == "path_expression"
}
