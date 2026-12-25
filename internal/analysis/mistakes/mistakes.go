// Package mistakes finds mistakes that are easy to make and hard to spot in a
// single file. Every check stays silent unless the file itself proves the
// mistake, so a finding is never a guess.
package mistakes

import (
	"cmp"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The codes are stable: clients and quick fixes key on them.
const (
	CodeImportsUsesConfig     = "imports-uses-config"
	CodeMixedModule           = "mixed-module"
	CodeListCallNeedsParens   = "list-call-needs-parens"
	CodeOverlaySelfReference  = "overlay-self-reference"
	CodeSystemdWrongSection   = "systemd-wrong-section"
	CodeUnknownSystemdSetting = "unknown-systemd-setting"
	CodeUnknownUnit           = "unknown-unit"
	CodeUntrackedFile         = "untracked-file" // for the caller of FileRefs
)

// maxHops bounds every climb and descent from one node, so that the work grows
// with the size of the file and not with its nesting.
const maxHops = 64

// Finding is one mistake. Title and Edits describe its quick fix, and are empty
// when no edit is known to be safe.
type Finding struct {
	syntax.Diagnostic
	Title string
	Edits []edit.Edit
}

// OptionData is what the checks ask of the options data. *options.Index has it.
type OptionData interface {
	// Type returns the documented type of the option at path.
	Type(path []string) (string, bool)
}

// Options says what the caller knows about the file.
type Options struct {
	// Module reports that the file passed the module check of package datadiag.
	Module bool
	// Data may be nil. The checks that need it then find nothing.
	Data OptionData
}

// checker holds the state of one Check call.
type checker struct {
	file     *scopes.File
	content  []byte
	options  Options
	findings []Finding
	// sets caches the merged content of literal sets by start byte, because many
	// findings can sit in the same set.
	sets map[int]*attrset.Set
	// steps counts the nodes looked at, for the growth test.
	steps int
}

// Check returns the mistakes in tree in source order. file is the scope analysis
// of the same tree.
func Check(tree *syntax.Tree, file *scopes.File, opts Options) []Finding {
	return newChecker(file, opts).run(tree)
}

func newChecker(file *scopes.File, opts Options) *checker {
	return &checker{file: file, options: opts}
}

func (c *checker) run(tree *syntax.Tree) []Finding {
	if tree == nil || c.file == nil {
		return nil
	}
	c.content = tree.Content()
	c.mixedModule(tree)
	tree.Walk(func(n syntax.Node) bool {
		c.steps++
		switch n.Kind() {
		case "binding":
			c.importsUsesConfig(n)
			c.systemdSetting(n)
		case "list_expression":
			c.listCall(n)
		case "function_expression":
			c.overlay(n)
		}
		return true
	})
	slices.SortStableFunc(c.findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
			cmp.Compare(a.Range.Start.Character, b.Range.Start.Character))
	})
	return c.findings
}

// report records a finding. The quick fix is dropped when it has no edits.
func (c *checker) report(at syntax.Range, code, message string, severity syntax.Severity, title string, edits []edit.Edit) {
	f := Finding{Diagnostic: syntax.Diagnostic{Message: message, Range: at, Code: code, Severity: severity}}
	if len(edits) > 0 {
		f.Title, f.Edits = title, edits
	}
	c.findings = append(c.findings, f)
}

// setOf is attrset.Of, once per set.
func (c *checker) setOf(n syntax.Node) *attrset.Set {
	if s, ok := c.sets[n.StartByte()]; ok {
		return s
	}
	if c.sets == nil {
		c.sets = map[int]*attrset.Set{}
	}
	s := attrset.Of(n)
	c.sets[n.StartByte()] = s
	c.steps += n.EndByte() - n.StartByte()
	return s
}

// lastName returns the name that ends a function expression: optional in both
// `lib.optional` and `optional`.
func lastName(function syntax.Node) string {
	switch function.Kind() {
	case "variable_expression":
		return function.Text()
	case "select_expression":
		if !function.ChildByFieldName("default").IsZero() {
			return ""
		}
		names := syntax.AttrPathOf(function.ChildByFieldName("attrpath"))
		if len(names) == 0 {
			return ""
		}
		name, _ := names[len(names)-1].Static()
		return name
	}
	return ""
}

// head peels the arguments off a curried application. It returns the function
// and how many arguments were peeled.
func head(n syntax.Node) (function syntax.Node, args int) {
	for range maxHops {
		f, _, ok := syntax.Application(n)
		if !ok {
			break
		}
		n = parens(f)
		args++
	}
	return n, args
}

func parens(n syntax.Node) syntax.Node {
	for n.Kind() == "parenthesized_expression" {
		inner := n.ChildByFieldName("expression")
		if inner.IsZero() {
			return n
		}
		n = inner
	}
	return n
}

// path returns the attribute path that the value of n is assigned to, from the
// nearest place this file cannot see past, such as a function body. It reports
// false when a name is computed, or n is no attribute value at all.
func (c *checker) path(n syntax.Node) (path []string, ok bool) {
	path, _, ok = c.pathTo(n)
	return path, ok
}

// pathTo is path, and also returns the node that the path stops at.
func (c *checker) pathTo(n syntax.Node) (path []string, stop syntax.Node, ok bool) {
	path, stop = scopes.AssignedPath(n, &c.steps)
	return path, stop, len(path) > 0
}

func isAttrset(n syntax.Node) bool {
	return n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression"
}
