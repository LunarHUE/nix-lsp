package scopes

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// settingname.go reads the last two names of an attribute path, such as serviceConfig
// and Restart. They say what a setting is even where the start of the path is not
// known: in a let binding, a function, or below a computed name.

// lastNames holds the last names of an attribute path. One that is not known, or not
// there, is "".
type lastNames [2]string

func (l *lastNames) add(names ...string) {
	for _, name := range names {
		l[0], l[1] = l[1], name
	}
}

// SettingAt returns the attribute name at pos, the name before it, and the range of
// the former.
func SettingAt(tree *syntax.Tree, pos syntax.Position) (parent, name string, r syntax.Range, ok bool) {
	if tree == nil {
		return "", "", syntax.Range{}, false
	}
	attrpath := deepestNodeAt(tree, pos)
	for !attrpath.IsZero() && attrpath.Kind() != "attrpath" {
		attrpath = attrpath.Parent()
	}
	i, segment, found := segmentUnderPos(attrpath, pos)
	if !found {
		return "", "", syntax.Range{}, false
	}
	name, ok = segmentValue(segment)
	if i > 0 {
		parent, _ = segmentValue(attrpath.NamedChildren()[i-1])
	} else if binding := attrpath.Parent(); binding.Kind() == "binding" {
		if outer := definitionOf(binding.Parent().Parent()); !outer.IsZero() {
			segments := outer.ChildByFieldName("attrpath").NamedChildren()
			if len(segments) > 0 {
				parent, _ = segmentValue(segments[len(segments)-1])
			}
		}
	}
	return parent, name, segment.Range(), ok && parent != ""
}

// definitionOf returns the binding whose value has the attributes of set, or a zero
// node. The set may be one side of `//` or a branch of an if.
func definitionOf(set syntax.Node) syntax.Node {
	if set.Kind() != "attrset_expression" && set.Kind() != "rec_attrset_expression" {
		return syntax.Node{}
	}
	for range maxUnwrap {
		if binding, ok := enclosingBinding(set); ok {
			return binding
		}
		set = mergedInto(set)
		if set.IsZero() {
			return set
		}
	}
	return syntax.Node{}
}

// mergedInto returns the nearest `//` or if around value that value is a result of. It
// looks through what enclosingBinding does.
func mergedInto(value syntax.Node) syntax.Node {
	for range maxUnwrap {
		parent := value.Parent()
		switch parent.Kind() {
		case "parenthesized_expression":
			value = parent
		case "let_expression", "with_expression", "assert_expression":
			if parent.ChildByFieldName("body") != value {
				return syntax.Node{}
			}
			value = parent
		case "if_expression":
			if parent.ChildByFieldName("condition") == value {
				return syntax.Node{}
			}
			return parent
		case "binary_expression":
			if parent.ChildByFieldName("operator").Text() != "//" {
				return syntax.Node{}
			}
			return parent
		default:
			if value = wrappedBy(value); value.IsZero() {
				return value
			}
		}
	}
	return syntax.Node{}
}

// SettingContext is a place where a name or a value can be typed in a set that is
// known by the name before it.
type SettingContext struct {
	// Parent is the name of the set. Name is the name whose value goes here, or "" where
	// a new name goes.
	Parent, Name string
	// InString says that the value goes in a string that is already open.
	InString bool
	Partial  string
	Replace  syntax.Range
	// Taken holds the names that the set has already.
	Taken map[string]bool
}

// Setting classifies the place for completion in one of the sets whose names isSet
// knows.
func (p *CompletionPlace) Setting(isSet func(name string) bool) (SettingContext, bool) {
	tree, content, c := p.tree, p.content, &p.c
	if tree == nil || c.inComment {
		return SettingContext{}, false
	}
	f := c.frame
	if c.inString() {
		if !f.literal || !isSet(f.names[0]) || f.names[1] == "" {
			return SettingContext{}, false
		}
		return SettingContext{
			Parent: f.names[0], Name: f.names[1], InString: true,
			Partial: string(content[f.text:p.off]), Replace: stringRange(tree, content, f.text, p.off),
		}, true
	}

	s := SettingContext{
		Partial: string(content[p.start:p.off]),
		Replace: syntax.Range{Start: tree.PositionAt(p.start), End: tree.PositionAt(p.end)},
	}
	if f.kind == frameSet && f.naming() {
		names := f.names
		var below []string
		if c.after(".") {
			names.add(f.attr...)
			below = f.attr
		} else if !c.after("{") && !c.after(";") {
			return SettingContext{}, false
		}
		if s.Parent = names[1]; !isSet(s.Parent) {
			return SettingContext{}, false
		}
		rest := tokensOf(content[p.end:])
		after, formals := rest.namesAfter(false)
		s.Taken = takenBelow(below, f.taken, after)
		if len(below) == 0 {
			c.takeSiblings(s.Taken, &rest)
		}
		return s, !formals
	}
	names := c.valueNames(f, len(c.tokens)-1)
	if s.Parent, s.Name = names[0], names[1]; !isSet(s.Parent) || s.Name == "" {
		return SettingContext{}, false
	}
	line, _, _ := strings.Cut(string(content[p.end:]), "\n")
	line = strings.TrimSpace(line)
	return s, line == "" || strings.IndexByte(";})#", line[0]) >= 0
}

// valueNames returns the last names that lead to a value that starts in f after token
// i, or none when that is only a part of a value, such as an argument.
func (c *cursor) valueNames(f *frame, i int) lastNames {
	names := f.names
	switch f.kind {
	case frameSet:
		if !f.inValue {
			return lastNames{}
		}
		names.add(f.attr...)
	case frameLet:
		if !f.inValue {
			return lastNames{}
		}
		names = lastNames{}
		names.add(f.attr...)
	case frameParen, frameBody, frameList:
	default:
		return lastNames{}
	}
	if f.module.skip == 0 {
		return names
	}
	if i >= 0 && c.tokens[i].Kind != syntax.TokenStringText {
		switch c.text(i) {
		case "//", "then", "else", ";":
			return names
		}
	}
	return lastNames{}
}

// takeSiblings adds to taken what the set around the one at the cursor defines for it
// with dotted names, as in `serviceConfig = { }; serviceConfig.User = "a";`. rest has
// the tokens after the word at the cursor.
func (c *cursor) takeSiblings(taken map[string]bool, rest *cursor) {
	brackets := 0
	for i := len(c.stack) - 1; i > 0; i-- {
		f := c.stack[i]
		if f.kind != frameBody {
			brackets++
		}
		outer := c.stack[i-1]
		if outer.kind != frameSet && outer.kind != frameLet {
			continue
		}
		if outer.attrOK && len(outer.attr) > 0 {
			for name := range takenBelow(outer.attr, outer.taken, rest.namesOutside(brackets)) {
				taken[name] = true
			}
		}
		return
	}
}
