package server

import (
	"context"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// usesoption.go finds the options that modules of the workspace declare, set and read.

// optionName is a name in the code that stands for an option.
type optionName struct {
	loc []string
	r   syntax.Range
	// declares is set for `options.a.b = mkOption { };`.
	declares bool
}

// optionNames returns the options that node names. wanted picks the names to look at,
// since finding out what they stand for costs more.
func optionNames(file *scopes.File, node syntax.Node, wanted func(syntax.AttrName) bool) (found []optionName) {
	read := func(base syntax.Node, path []string, at syntax.AttrName) {
		if o := file.Origin(base); o.Kind == scopes.OriginConfig {
			found = append(found, optionName{loc: slices.Concat(o.Rest, path), r: at.Range()})
		}
	}
	// set adds a name that an entry of a set has. value is zero in an inherit.
	set := func(path []string, at syntax.AttrName, last bool, value syntax.Node) {
		outer, ok := modulePath(node.Parent().Parent())
		if !ok {
			return
		}
		name := optionName{loc: slices.Concat(outer, path), r: at.Range()}
		if last && node.Kind() == "binding" {
			// The same range as go to definition gives for the attribute.
			name.r = node.ChildByFieldName("attrpath").Range()
		}
		switch first := name.loc[0]; {
		case first == "options":
			kind := syntax.Unwrap(value).Kind()
			// Only the whole path is an option. A set holds more of them.
			if !last || kind == "attrset_expression" || kind == "rec_attrset_expression" {
				return
			}
			name.declares = true
			name.loc = name.loc[1:]
		case first == "config":
			name.loc = name.loc[1:]
		}
		found = append(found, name)
	}
	defer func() {
		// Submodules and small module systems of their own have options such as
		// `package` or `services`, and nothing tells which system a file is for.
		found = slices.DeleteFunc(found, func(name optionName) bool { return len(name.loc) < 2 })
	}()
	switch node.Kind() {
	case "select_expression", "binding":
		var path []string
		segments := syntax.AttrPathOf(node.ChildByFieldName("attrpath"))
		for i, segment := range segments {
			name, ok := segment.Static()
			if !ok {
				break
			}
			path = append(path, name)
			switch {
			case !wanted(segment):
			case node.Kind() == "binding":
				set(path, segment, i == len(segments)-1, node.ChildByFieldName("expression"))
			default:
				read(node.ChildByFieldName("expression"), path, segment)
			}
		}
	case "inherit", "inherit_from":
		for _, attr := range syntax.AttrPathOf(node.ChildByFieldName("attrs")) {
			name, ok := attr.Static()
			if !ok || !wanted(attr) {
				continue
			}
			if node.Kind() == "inherit_from" {
				read(node.ChildByFieldName("expression"), []string{name}, attr)
			}
			set([]string{name}, attr, true, syntax.Node{})
		}
	}
	return found
}

// maxOptionNames is more names than any option has. It keeps the walk out of a set
// short, since that walk starts again for every name inside.
const maxOptionNames = 32

// modulePath returns the names around set from the top of the module that it is in.
// It fails for a set that is not a plain part of a module, such as the argument of a
// function.
func modulePath(set syntax.Node) (path []string, ok bool) {
	if k := set.Kind(); k != "attrset_expression" && k != "rec_attrset_expression" {
		return nil, false
	}
	module := false // a function is around the set, so only a module can be
	for n := set; ; {
		parent := n.Parent()
		if parent.Parent().IsZero() {
			return path, true
		}
		switch parent.Kind() {
		case "parenthesized_expression":
		case "let_expression", "with_expression", "assert_expression", "function_expression":
			if parent.ChildByFieldName("body") != n {
				return nil, false
			}
			module = module || parent.Kind() == "function_expression"
		case "apply_expression":
			if !scopes.WrapsDefinition(parent, n) {
				return nil, false
			}
		case "list_expression":
			outer := parent.Parent()
			for outer.Kind() == "parenthesized_expression" {
				outer = outer.Parent()
			}
			if outer.Kind() == "binding" {
				return path, isModuleList(outer)
			}
			if outer.Kind() != "apply_expression" || module {
				return nil, false
			}
		case "binding":
			if isModuleBinding(parent) {
				return path, true
			}
			names, static := syntax.StaticPath(parent.ChildByFieldName("attrpath"))
			outer := parent.Parent().Parent()
			if k := outer.Kind(); module || !static || k != "attrset_expression" && k != "rec_attrset_expression" {
				return nil, false
			}
			path = slices.Concat(names, path)
			if len(path) > maxOptionNames {
				return nil, false
			}
			parent = outer
		default:
			return nil, false
		}
		n = parent
	}
}

func isModuleList(binding syntax.Node) bool {
	names := syntax.AttrPathOf(binding.ChildByFieldName("attrpath"))
	if len(names) == 0 {
		return false
	}
	switch name, _ := names[len(names)-1].Static(); name {
	case "imports", "modules", "sharedModules", "extraModules":
		return true
	}
	return false
}

// isModuleBinding reports whether the binding holds a module: `nixosModules.a = `, or
// a machine of a NixOS test.
func isModuleBinding(binding syntax.Node) bool {
	names := syntax.AttrPathOf(binding.ChildByFieldName("attrpath"))
	if len(names) == 1 {
		outer := binding.Parent().Parent().Parent()
		for outer.Kind() == "parenthesized_expression" {
			outer = outer.Parent()
		}
		if outer.Kind() == "binding" {
			names = slices.Concat(syntax.AttrPathOf(outer.ChildByFieldName("attrpath")), names)
		}
	}
	if len(names) < 2 {
		return false
	}
	switch group, _ := names[len(names)-2].Static(); group {
	case "nixosModules", "darwinModules", "homeModules", "homeManagerModules", "flakeModules", "nodes":
		return true
	}
	return false
}

// optionAt returns the option that the name at pos stands for.
func optionAt(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (name optionName, ok bool) {
	offset := tree.OffsetAt(pos)
	tree.Walk(func(n syntax.Node) bool {
		if offset < n.StartByte() || n.EndByte() < offset {
			return false
		}
		if n.Kind() == "interpolation" {
			ok = false // a name in here is not the name around it
			return true
		}
		here := func(a syntax.AttrName) bool {
			r := a.Range()
			return !positionLess(pos, r.Start) && !positionLess(r.End, pos)
		}
		if names := optionNames(file, n, here); len(names) > 0 {
			// `inherit (config.a) b;` reads one option and may set another.
			name, ok = names[0], true
		}
		return true
	})
	return name, ok
}

// optionSearch finds the declarations and the uses of an option.
type optionSearch struct {
	h    *Handler
	loc  []string
	from use // where the question comes from
	// declarationsOnly leaves the uses out.
	declarationsOnly bool
}

func (s *optionSearch) names() []string {
	if s.declarationsOnly {
		return append([]string{"options"}, s.loc...)
	}
	return s.loc[len(s.loc)-1:] // the rest can be in what a caller passes
}

func (s *optionSearch) mayUse(_ string, content []byte) bool {
	return s.declarationsOnly || hasNames(content, s.loc) || readsPassed(content, s.loc)
}

// readsPassed reports whether a file may read the option loc through an argument that is
// not one of a module, as in `cfg.mode`.
func readsPassed(content []byte, loc []string) bool {
	tokens := slices.DeleteFunc(syntax.Lex(content), func(t syntax.Token) bool { return t.Kind == syntax.TokenComment })
	text := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(content[tokens[i].Start:tokens[i].End])
	}
	if !symbols.TakesMore(content) {
		return false
	}
	inherits, last := false, loc[len(loc)-1]
	for i := range tokens {
		switch text(i) {
		case "inherit":
			inherits = text(i+1) == "("
		case ";":
			inherits = false
		case last:
			at := i
			if tokens[i].Kind == syntax.TokenStringText {
				at-- // a."b"
			}
			if inherits || text(at-1) == "." && endOfOption(text, at-2, loc[:len(loc)-1]) {
				return true
			}
		}
	}
	return false
}

// endOfOption reports whether the names that end at token i are the last ones of loc,
// after something that may be a part of the option too.
func endOfOption(text func(int) string, i int, loc []string) bool {
	for ; text(i-1) == "."; i -= 2 {
		if text(i) == "\"" || text(i) == "}" {
			return true
		}
		if len(loc) == 0 || text(i) != loc[len(loc)-1] {
			return false
		}
		loc = loc[:len(loc)-1]
	}
	return true
}

func (s *optionSearch) find(ctx context.Context, doc *document) ([]use, error) {
	file, err := s.h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	last := s.loc[len(s.loc)-1]
	wanted := func(a syntax.AttrName) bool {
		name, ok := a.Static()
		return ok && name == last
	}
	var uses []use
	doc.tree.Walk(func(n syntax.Node) bool {
		for _, name := range optionNames(file, n, wanted) {
			if slices.Equal(name.loc, s.loc) && (name.declares || !s.declarationsOnly) {
				uses = append(uses, use{path: doc.path, r: name.r, declares: name.declares})
			}
		}
		return true
	})
	return uses, nil
}

// settle splits what the search found into declarations and uses. NixOS and Home
// Manager modules can declare options with the same name. A name then belongs to the
// declaration on its own side, if there is one.
func (s *optionSearch) settle(doc *document, found []use) (declarations, uses []use) {
	home := func(u use) bool { return inHomeDirectory(&document{path: u.path, state: doc.state}) }
	side := home(s.from)
	other := false // the other side has its own declaration
	for _, u := range found {
		if u.declares && home(u) == side {
			declarations = append(declarations, u)
		}
		other = other || u.declares && home(u) != side
	}
	if len(declarations) == 0 {
		// Then the names on both sides mean what the other side declares.
		for _, u := range found {
			if u.declares {
				declarations = append(declarations, u)
			}
		}
		other = false
	}
	if len(declarations) == 0 {
		return nil, nil
	}
	for _, u := range found {
		if !u.declares && (home(u) == side || !other) {
			uses = append(uses, u)
		}
	}
	return declarations, uses
}

// optionDefinitions returns where the workspace declares the option at pos.
func (h *Handler) optionDefinitions(ctx context.Context, doc *document, pos syntax.Position) ([]Location, error) {
	file, err := h.scopesOf(ctx, doc)
	if err != nil {
		return nil, err
	}
	name, ok := optionAt(doc.tree, file, pos)
	if !ok || name.declares {
		return nil, nil
	}
	s := &optionSearch{h: h, loc: name.loc, from: use{path: doc.path, r: name.r}, declarationsOnly: true}
	found, err := searchFiles(ctx, doc, []search{s})
	if err != nil {
		return nil, err
	}
	declarations, _ := s.settle(doc, found[0])
	return located(doc.snap, declarations), nil
}
