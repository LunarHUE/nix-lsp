package scopes

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// dataread.go finds the reads of keys of JSON and TOML files, and what says that a key can
// be missing.

// DataRead is a name, or a path of them, selected from what a data file has.
type DataRead struct {
	// From is the set the names are selected from. Its Kind is OriginData.
	From  Origin
	Names []DataName
}

// DataName is one name of a DataRead.
type DataName struct {
	Text  string
	Range syntax.Range
}

// DataReads returns the reads of data files in tree whose names are all written out, and
// that fail if a key is missing. f must not know what callers pass: other callers can pass
// other things.
func (f *File) DataReads(tree *syntax.Tree) (reads []DataRead) {
	tree.Walk(func(n syntax.Node) bool {
		from := n.ChildByFieldName("expression")
		switch n.Kind() {
		case "select_expression":
			if !n.ChildByFieldName("default").IsZero() || fallsBack(n) {
				break
			}
			read := DataRead{From: f.Origin(from)}
			if read.From.Kind != OriginData {
				break
			}
			for _, segment := range n.ChildByFieldName("attrpath").NamedChildren() {
				name, ok := syntax.StaticName(segment)
				if !ok {
					return true
				}
				read.Names = append(read.Names, DataName{name, segment.Range()})
			}
			reads = append(reads, read)
		case "inherit_from":
			o := f.Origin(from)
			if o.Kind != OriginData {
				break
			}
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				if name, ok := syntax.StaticName(attr); ok {
					reads = append(reads, DataRead{o, []DataName{{name, attr.Range()}}})
				}
			}
		}
		return true
	})
	return reads
}

// fallsBack reports whether n is all that is in parentheses in front of `or`. That `or`
// does not help Nix, but the author expects that the key can be missing.
func fallsBack(n syntax.Node) bool {
	parent := n.Parent()
	for parent.Kind() == "parenthesized_expression" {
		n, parent = parent, parent.Parent()
	}
	return parent.Kind() == "apply_expression" && parent.ChildByFieldName("argument").Text() == "or" ||
		parent.Kind() == "select_expression" && !parent.ChildByFieldName("default").IsZero()
}

// DataDoubts is what makes a missing key no mistake for certain, apart from the guards that
// diag knows.
type DataDoubts struct {
	// Names are tested somewhere, or could be: every string counts.
	Names map[string]bool
	// Files are the paths of the data files that some condition depends on, since a file
	// that has other keys can lead to the other branch.
	Files map[string]bool
}

// conditional are the library functions whose first argument is a condition.
var conditional = []string{"optional", "optionals", "optionalString", "optionalAttrs", "mkIf"}

// DataDoubts returns the doubts about the reads in tree.
func (f *File) DataDoubts(tree *syntax.Tree) *DataDoubts {
	d := &DataDoubts{Names: map[string]bool{}, Files: map[string]bool{}}
	seen := map[syntax.Range]bool{}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "has_attr_expression":
			d.tested(n.ChildByFieldName("attrpath"))
		case "select_expression":
			if !n.ChildByFieldName("default").IsZero() {
				d.tested(n.ChildByFieldName("attrpath"))
			}
		case "string_expression", "indented_string_expression":
			if text, ok := syntax.StaticName(n); ok && n.Parent().Kind() != "attrpath" && n.Parent().Kind() != "inherited_attrs" {
				d.Names[text] = true
			}
		case "if_expression":
			d.condition(f, n.ChildByFieldName("condition"), seen)
		case "binary_expression":
			switch n.ChildByFieldName("operator").Text() {
			case "&&", "||", "->":
				d.condition(f, n.ChildByFieldName("left"), seen)
			}
		case "apply_expression":
			function := syntax.Unwrap(n.ChildByFieldName("function")).Text()
			if slices.Contains(conditional, function[strings.LastIndexByte(function, '.')+1:]) {
				d.condition(f, n.ChildByFieldName("argument"), seen)
			}
		}
		return true
	})
	return d
}

func (d *DataDoubts) tested(attrpath syntax.Node) {
	for _, segment := range attrpath.NamedChildren() {
		if name, ok := syntax.StaticName(segment); ok {
			d.Names[name] = true
		}
	}
}

// condition records the data files that expr depends on, also by way of names. seen has
// each expression that was already looked at.
func (d *DataDoubts) condition(f *File, expr syntax.Node, seen map[syntax.Range]bool) {
	if expr.IsZero() || seen[expr.Range()] {
		return
	}
	seen[expr.Range()] = true
	visit := func(n syntax.Node) {
		if o := f.Origin(n); o.Kind == OriginData {
			d.Files[o.Path] = true
		}
		r := f.ReferenceAt(n.Range().Start)
		if r == nil || r.Target == nil {
			return
		}
		value := r.Target.Value
		if value.IsZero() {
			value = r.Target.InheritSource()
		}
		d.condition(f, value, seen)
	}
	var walk func(n syntax.Node)
	walk = func(n syntax.Node) {
		if n.Kind() == "variable_expression" {
			visit(n)
			return
		}
		for _, child := range n.NamedChildren() {
			if n.Kind() == "inherited_attrs" && n.Parent().Kind() == "inherit" {
				visit(child)
			}
			walk(child)
		}
	}
	walk(expr)
}
