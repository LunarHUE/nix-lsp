package scopes

import "github.com/wesleybaldwin/nix-lsp/internal/syntax"

// optionmodule.go finds the module that an option path is written in. A path in a
// submodule starts at the option that has the submodule, not at the top.

// OptionModule is the expression that gives a module.
type OptionModule struct {
	// Functions has the starts of the functions that return the module, innermost
	// first.
	Functions []syntax.Position
	// TakesConfig says that one of them has a parameter config, as only modules do.
	TakesConfig bool
	// Whole says that the module is what the file returns.
	Whole bool
}

// OptionModuleAt returns the module that the option path at pos belongs to: the one
// that gets the config which the path is read from, or the one that the sets around a
// definition make up.
func (f *File) OptionModuleAt(tree *syntax.Tree, pos syntax.Position) OptionModule {
	if tree == nil {
		return OptionModule{}
	}
	for node := deepestTouching(tree, pos); !node.IsZero(); node = node.Parent() {
		switch node.Kind() {
		case "select_expression", "inherit_from":
			if config := f.configOf(node.ChildByFieldName("expression")); !config.IsZero() {
				return moduleTaking(config)
			}
			if f.passed != nil && f.Origin(node.ChildByFieldName("expression")).Kind == OriginConfig {
				return OptionModule{TakesConfig: true} // a caller passes a part of config
			}
			return OptionModule{}
		case "attrset_expression", "rec_attrset_expression":
			return moduleOf(node)
		case "binding":
			return moduleOf(node.Parent().Parent())
		}
	}
	return OptionModule{}
}

// CompletionModuleAt is OptionModuleAt for a cursor in a file that can be half typed.
func (f *File) CompletionModuleAt(tree *syntax.Tree, pos syntax.Position) OptionModule {
	if tree == nil {
		return OptionModule{}
	}
	content := tree.Content()
	start, end := wordAt(content, tree.OffsetAt(pos))
	c := scanCursor(content[:start])
	if c.inString() || c.frame.naming() {
		best := tree
		for candidate := range completionTrees(tree, content, start, end, "") {
			if candidate.ErrorCount() < best.ErrorCount() {
				best = candidate
			}
		}
		return f.OptionModuleAt(best, best.PositionAt(start))
	}
	if f, tree = repaired(f, tree, content, start, end, c.frame); f == nil {
		return OptionModule{}
	}
	return f.OptionModuleAt(tree, tree.PositionAt(start))
}

// configOf returns the variable config that expr is a part of, also through names as in
// `cfg = config.services.x;`.
func (f *File) configOf(expr syntax.Node) syntax.Node {
	for range maxUnwrap {
		expr = syntax.Unwrap(expr)
		switch expr.Kind() {
		case "select_expression":
			expr = expr.ChildByFieldName("expression")
			continue
		case "variable_expression", "identifier":
		default:
			return syntax.Node{}
		}
		r := f.ReferenceAt(expr.Range().Start)
		if r == nil || r.Target == nil || r.Target.Var == nil || r.Target.Kind == Param || r.Target.Kind == FormalParam {
			if expr.Text() == "config" {
				return expr
			}
			return syntax.Node{}
		}
		entry := r.Target.Var.Defs[0].entry
		if entry.Kind() == "inherit" || r.Target.Dotted {
			return syntax.Node{}
		}
		expr = entry.ChildByFieldName("expression")
	}
	return syntax.Node{}
}

// Module returns the module that gets the config which an OriginConfig is a part of.
func (o Origin) Module() OptionModule {
	if o.config.IsZero() {
		return OptionModule{TakesConfig: true}
	}
	return moduleTaking(o.config)
}

// moduleTaking returns the module whose parameter config is.
func moduleTaking(config syntax.Node) OptionModule {
	for node := config.Parent(); !node.IsZero(); node = node.Parent() {
		if node.Kind() == "function_expression" && takesConfig(node) {
			m := moduleOf(node.ChildByFieldName("body"))
			m.TakesConfig = true
			return m
		}
	}
	return OptionModule{TakesConfig: true}
}

func takesConfig(function syntax.Node) bool {
	for _, formal := range function.ChildByFieldName("formals").NamedChildren() {
		if formal.ChildByFieldName("name").Text() == "config" {
			return true
		}
	}
	return function.ChildByFieldName("universal").Text() == "config"
}

// moduleOf returns the module that node, a set in it, is part of.
func moduleOf(node syntax.Node) OptionModule {
	for range maxUnwrap {
		outer, ok := enclosingBinding(node)
		if !ok {
			break
		}
		node = outer.Parent().Parent()
	}
	var m OptionModule
	for {
		parent := node.Parent()
		switch parent.Kind() {
		case "source_code":
			m.Whole = true
			return m
		case "parenthesized_expression":
		case "function_expression":
			m.Functions = append(m.Functions, parent.Range().Start)
			m.TakesConfig = m.TakesConfig || takesConfig(parent)
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != node {
				return m
			}
		default:
			if parent = wrappedBy(node); parent.IsZero() {
				return m
			}
		}
		node = parent
	}
}
