package mistakes

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// importsUsesConfig reports `imports` whose list cannot be built without the
// module's own `config`. Nix collects all imports first and only then computes
// config, so the evaluation never ends.
func (c *checker) importsUsesConfig(binding syntax.Node) {
	if name := binding.ChildByFieldName("attrpath"); string(c.content[name.StartByte():name.EndByte()]) != "imports" || binding.HasError() {
		return
	}
	config, ok := c.ownConfig(binding.Parent().Parent())
	if !ok {
		return
	}
	f := forcer{c, config, maxHops}
	use, ok := f.list(binding.ChildByFieldName("expression"))
	if !ok {
		return
	}
	c.report(use.Range(), CodeImportsUsesConfig,
		"Nix needs `imports` before `config` exists, so this never finishes. Import the file always, and use `mkIf` inside it.",
		syntax.SeverityError, "", nil)
}

// ownConfig returns the name `config` in the parameters of the module function
// that returns set.
func (c *checker) ownConfig(set syntax.Node) (syntax.Range, bool) {
	n := set
	if !isAttrset(n) {
		return syntax.Range{}, false
	}
	for range maxHops {
		c.steps++
		parent := n.Parent()
		if parent.Kind() != "parenthesized_expression" && parent.ChildByFieldName("body") != n {
			return syntax.Range{}, false
		}
		n = parent
		if n.Kind() == "function_expression" {
			break
		}
	}
	if !c.isModulePosition(n) {
		return syntax.Range{}, false
	}
	return c.configFormal(n)
}

// configFormal returns the name `config` in the parameters of a function that
// can be a module.
func (c *checker) configFormal(function syntax.Node) (syntax.Range, bool) {
	formals := function.ChildByFieldName("formals")
	// The module system passes more arguments than any module names. Without the
	// `...` this is some other function, and its config can be anything.
	if formals.ChildByFieldName("ellipses").IsZero() {
		return syntax.Range{}, false
	}
	for _, formal := range formals.NamedChildren() {
		c.steps++
		if name := formal.ChildByFieldName("name"); name.Text() == "config" {
			return name.Range(), true
		}
	}
	return syntax.Range{}, false
}

// isModulePosition reports whether function is the whole file, a list element or
// an attribute's value. A function in a let or an argument is called by the
// file's own code, which can pass any config it likes.
func (c *checker) isModulePosition(function syntax.Node) bool {
	n := function
	for range maxHops {
		c.steps++
		parent := n.Parent()
		switch parent.Kind() {
		case "source_code", "list_expression":
			return true
		case "binding":
			return isAttrset(parent.Parent().Parent())
		case "parenthesized_expression", "let_expression", "with_expression", "assert_expression":
		default:
			return false
		}
		n = parent
	}
	return false
}

// strict maps a function to its number of arguments and the index of the one it
// always evaluates.
var strict = map[string]struct{ args, index int }{
	"optional": {2, 0}, "optionals": {2, 0}, "import": {1, 0}, "map": {2, 1}, "filter": {2, 1},
	"attrValues": {1, 0}, "attrNames": {1, 0}, "concatLists": {1, 0}, "flatten": {1, 0}, "toString": {1, 0},
}

// forcer looks for the use of config that Nix must evaluate to evaluate an
// expression. It follows only what is always evaluated: a condition but not its
// branches, the left of `&&` but not the right, and no function arguments
// except for the functions in strict.
type forcer struct {
	*checker
	config syntax.Range
	fuel   int
}

// list returns the use needed for n and for every element of the list it gives.
func (f *forcer) list(n syntax.Node) (syntax.Node, bool) {
	if f.fuel--; f.fuel < 0 {
		return syntax.Node{}, false
	}
	switch n.Kind() {
	case "parenthesized_expression":
		return f.list(n.ChildByFieldName("expression"))
	case "let_expression", "with_expression":
		return f.list(n.ChildByFieldName("body"))
	case "list_expression":
		for _, element := range n.NamedChildren() {
			f.steps++
			// Each element gets its own allowance, so a long list is read to its end.
			each := forcer{f.checker, f.config, f.fuel}
			if use, ok := each.value(element); ok {
				return use, true
			}
		}
		return syntax.Node{}, false
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() == "++" {
			if use, ok := f.list(n.ChildByFieldName("left")); ok {
				return use, true
			}
			return f.list(n.ChildByFieldName("right"))
		}
	}
	return f.value(n)
}

// value returns the use needed to evaluate n itself, not what is inside it.
func (f *forcer) value(n syntax.Node) (syntax.Node, bool) {
	none := syntax.Node{}
	if f.fuel--; f.fuel < 0 {
		return none, false
	}
	f.steps++
	if _, _, ok := syntax.Application(n); ok {
		return f.call(n)
	}
	switch n.Kind() {
	case "variable_expression":
		ref := f.file.ReferenceAt(n.Range().Start)
		if ref == nil || ref.Target == nil {
			return none, false
		}
		target := ref.Target
		if target.NameRange == f.config && target.Kind == scopes.FormalParam {
			return n, true
		}
		if target.Kind == scopes.LetBinding && !target.Dotted && len(target.Var.Defs) == 1 {
			_, ok := f.value(target.Value)
			return n, ok // the use in `imports` is the one to change
		}
		return none, false
	case "parenthesized_expression", "select_expression", "has_attr_expression":
		return f.value(n.ChildByFieldName("expression"))
	case "let_expression", "with_expression":
		return f.value(n.ChildByFieldName("body"))
	case "if_expression", "assert_expression":
		return f.value(n.ChildByFieldName("condition"))
	case "unary_expression":
		return f.value(n.ChildByFieldName("argument"))
	case "binary_expression":
		if use, ok := f.value(n.ChildByFieldName("left")); ok {
			return use, true
		}
		if slices.Contains([]string{"&&", "||", "->"}, n.ChildByFieldName("operator").Text()) {
			return none, false
		}
		return f.value(n.ChildByFieldName("right"))
	case "string_expression", "indented_string_expression", "path_expression":
		for _, part := range n.NamedChildren() {
			if part.Kind() == "interpolation" {
				if use, ok := f.value(part.ChildByFieldName("expression")); ok {
					return use, true
				}
			}
		}
	}
	return none, false
}

// call returns the use needed for a function call: the one in the function, or
// in an argument the function is known to evaluate.
func (f *forcer) call(n syntax.Node) (syntax.Node, bool) {
	var args []syntax.Node
	function := n
	for range maxHops {
		inner, argument, ok := syntax.Application(function)
		if !ok {
			break
		}
		f.steps++
		function, args = parens(inner), append(args, argument)
	}
	slices.Reverse(args)
	if use, ok := f.value(function); ok {
		return use, true
	}
	known, ok := strict[lastName(function)]
	if !ok || len(args) != known.args || f.redefined(function) {
		return syntax.Node{}, false
	}
	return f.value(args[known.index])
}

// redefined reports whether function is a name this file gives its own meaning.
func (f *forcer) redefined(function syntax.Node) bool {
	if function.Kind() != "variable_expression" {
		return false
	}
	ref := f.file.ReferenceAt(function.Range().Start)
	return ref == nil || ref.Target != nil && ref.Target.Kind != scopes.Builtin && ref.Target.Kind != scopes.InheritEntry
}
