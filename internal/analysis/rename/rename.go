// Package rename works out the edits that give a variable another name. It
// refuses with a Refusal whenever it cannot show that the program keeps its
// meaning.
package rename

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Refusal says in plain words why a name cannot be changed.
type Refusal string

func (r Refusal) Error() string { return string(r) }

func refuse(format string, args ...any) error {
	return Refusal(fmt.Sprintf(format, args...))
}

// Symbol is a variable that can be renamed, as found under a cursor.
type Symbol struct {
	Name string
	// Range is the occurrence under the cursor.
	Range syntax.Range

	tree     *syntax.Tree
	file     *scopes.File
	variable *scopes.Variable
}

// Result is what a rename changes in the file of the variable.
type Result struct {
	Edits []edit.Edit
	// Argument is set when the variable is an argument of the function the file
	// evaluates to. The edits are only right together with those of its Callers.
	Argument *Argument
}

// Prepare returns the variable at pos, nil when there is no name there, or a
// Refusal when there is one that cannot be renamed.
func Prepare(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (*Symbol, error) {
	symbol, ok := file.SymbolAt(pos)
	if !ok {
		if brokenNameAt(tree, pos) {
			return nil, refuse("There is a syntax error around this name. Fix it before renaming.")
		}
		return nil, nil
	}
	s := &Symbol{Range: symbol.Range(), tree: tree, file: file}
	ref, binding := symbol.Ref, symbol.Binding
	switch {
	case binding != nil && binding.Var != nil:
		// In `let inherit x;` this is the name the entry defines. The one it uses
		// can be renamed from any other place.
		s.Name, s.variable = binding.Name, binding.Var
	case ref != nil:
		s.Name = ref.Name
		switch {
		case ref.Target != nil && ref.Target.Kind == scopes.Builtin:
			return nil, refuse("%s is built into Nix and cannot be renamed.", ref.Name)
		case ref.Target != nil:
			s.variable = ref.Target.Var
		case brokenNameAt(tree, pos):
			return nil, refuse("There is a syntax error around %s. Fix it before renaming.", ref.Name)
		case ref.WithUncertain:
			return nil, refuse("%s can only come from a `with`, so where it is defined is not known.", ref.Name)
		default:
			return nil, refuse("%s is not defined in this file.", ref.Name)
		}
	case binding.Dynamic:
		return nil, nil
	default:
		return nil, refuse("%s is an attribute, not a variable. Other code may read it by this name.", binding.Name)
	}
	if reserved(s.Name) {
		return nil, refuse("Nix itself looks up %s, so it cannot be renamed.", s.Name)
	}
	if scopeBroken(tree, s.variable) {
		return nil, refuse("There is a syntax error where %s is visible. Fix it before renaming.", s.Name)
	}
	return s, nil
}

// Rename returns the edits that change the variable's name to newName.
func (s *Symbol) Rename(ctx context.Context, newName string) (Result, error) {
	if len(newName) > 2 && newName[0] == '"' && newName[len(newName)-1] == '"' && !strings.ContainsAny(newName, `\$`) {
		newName = newName[1 : len(newName)-1]
	}
	if newName == s.Name {
		return Result{}, nil
	}
	if newName == "" {
		return Result{}, notValid(newName)
	}
	if reserved(newName) {
		return Result{}, refuse("Nix itself looks up %s, so a variable of that name would change what the code does.", newName)
	}
	p := newPlan(ctx, s.tree, s.file, s.Name, newName)
	if err := p.rename(s.variable); err != nil {
		return Result{}, err
	}
	edits, err := p.finish()
	if err != nil {
		return Result{}, err
	}
	result := Result{Edits: edits}
	if p.outsideArgs >= 0 {
		result.Argument = &Argument{Name: s.Name, NewName: newName, args: p.outsideArgs}
	}
	return result, nil
}

// reserved reports whether Nix looks name up by itself: operators and search
// paths are calls of these, and __curPos never is a variable.
func reserved(name string) bool {
	switch name {
	case "__sub", "__mul", "__div", "__lessThan", "__findFile", "__nixPath", "__curPos", "__overrides":
		return true
	}
	return false
}

func notValid(name string) error {
	if slices.Contains([]string{"if", "then", "else", "assert", "with", "let", "in", "rec", "inherit", "or"}, name) {
		return refuse("%s is a Nix keyword and cannot be a variable name.", name)
	}
	return refuse("%q is not a valid Nix variable name.", name)
}

// brokenNameAt reports whether pos is on a name inside code the parser gave up on.
func brokenNameAt(tree *syntax.Tree, pos syntax.Position) bool {
	node := deepest(tree, tree.OffsetAt(pos))
	if kind := node.Kind(); kind != "identifier" && kind != "variable_expression" {
		return false
	}
	return insideError(node)
}

func insideError(node syntax.Node) bool {
	for ; !node.IsZero(); node = node.Parent() {
		if node.Kind() == "ERROR" {
			return true
		}
	}
	return false
}

// scopeBroken reports whether the code that can see v has a syntax error.
func scopeBroken(tree *syntax.Tree, v *scopes.Variable) bool {
	if !tree.Root().HasError() {
		return false
	}
	r := v.Defs[0].DefScope.Range
	start, end := tree.OffsetAt(r.Start), tree.OffsetAt(r.End)
	node := deepest(tree, tree.OffsetAt(v.Defs[0].NameRange.Start))
	for !node.IsZero() && (node.StartByte() > start || node.EndByte() < end) {
		node = node.Parent()
	}
	return node.IsZero() || node.HasError() || insideError(node)
}

// deepest returns the smallest named node at offset. Between two nodes it takes
// the one that starts there, unless only the one before is a name.
func deepest(tree *syntax.Tree, offset int) syntax.Node {
	node := tree.Root()
	for {
		var next, name syntax.Node // name is a name that ends where next starts
		for _, child := range node.NamedChildren() {
			if child.StartByte() > offset {
				break
			}
			if child.EndByte() < offset {
				continue
			}
			name = syntax.Node{}
			if isName(next) && child.StartByte() == offset && !isName(child) {
				name = next
			}
			next = child
		}
		switch {
		case !name.IsZero():
			node = name
		case !next.IsZero():
			node = next
		default:
			return node
		}
	}
}

func isName(node syntax.Node) bool {
	return node.Kind() == "identifier" || node.Kind() == "variable_expression"
}

// SelectionRanges returns the ranges around pos that an editor selects one after
// another, from the smallest. Each one is larger than the one before.
func SelectionRanges(tree *syntax.Tree, pos syntax.Position) []syntax.Range {
	var ranges []syntax.Range
	start, end := -1, -1
	for node := deepest(tree, tree.OffsetAt(pos)); !node.IsZero(); node = node.Parent() {
		if node.StartByte() == start && node.EndByte() == end {
			continue
		}
		start, end = node.StartByte(), node.EndByte()
		ranges = append(ranges, node.Range())
	}
	return ranges
}
