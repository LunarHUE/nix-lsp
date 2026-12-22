package fetchers

import (
	"net/url"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Limits for one call. Definitions can use each other in circles or double a
// string at every step.
const (
	maxSteps  = 100
	maxLength = 4096
)

// evaluator finds the value of an expression without evaluating the file. It
// knows literals, `+`, let bindings, rec sets and finalAttrs.
type evaluator struct {
	tree  *syntax.Tree
	file  *scopes.File
	steps int
}

// text returns the string n is.
func (e *evaluator) text(n syntax.Node) (string, bool) {
	n, ok := e.resolve(n)
	if !ok {
		return "", false
	}
	switch n.Kind() {
	case "uri_expression":
		return n.Text(), true
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() != "+" {
			return "", false
		}
		left, ok := e.text(n.ChildByFieldName("left"))
		if !ok {
			return "", false
		}
		right, ok := e.text(n.ChildByFieldName("right"))
		return left + right, ok && len(left)+len(right) <= maxLength
	case "string_expression":
	default:
		return "", false
	}
	if n.HasError() || strings.Contains(n.Text(), "\r") {
		return "", false // Nix normalizes carriage returns inside strings
	}
	var value strings.Builder
	for _, part := range n.NamedChildrenWithComments() {
		piece := part.Text()
		switch part.Kind() {
		case "string_fragment":
		case "escape_sequence", "dollar_escape":
			escaped, found := strings.CutPrefix(piece, `\`)
			if !found || escaped == "n" || escaped == "r" || escaped == "t" {
				return "", false // no address or name has one
			}
			piece = escaped
		case "interpolation":
			if piece, ok = e.text(part.ChildByFieldName("expression")); !ok {
				return "", false
			}
		default:
			return "", false
		}
		value.WriteString(piece)
		if value.Len() > maxLength {
			return "", false
		}
	}
	return value.String(), true
}

// resolve follows variables and selections to the expression that defines them.
func (e *evaluator) resolve(n syntax.Node) (syntax.Node, bool) {
	for {
		if e.steps++; e.steps > maxSteps {
			return syntax.Node{}, false
		}
		n = unparen(n)
		ok := true
		switch n.Kind() {
		case "variable_expression":
			n, ok = e.variable(n.Range().Start)
		case "select_expression":
			path, static := syntax.StaticPath(n.ChildByFieldName("attrpath"))
			if !static || len(path) != 1 || !n.ChildByFieldName("default").IsZero() {
				return syntax.Node{}, false
			}
			n, ok = e.attribute(n.ChildByFieldName("expression"), path[0])
		default:
			return n, !n.IsZero()
		}
		if !ok {
			return syntax.Node{}, false
		}
	}
}

// variable returns the definition of the name at pos.
func (e *evaluator) variable(pos syntax.Position) (syntax.Node, bool) {
	for {
		if e.steps++; e.steps > maxSteps {
			return syntax.Node{}, false
		}
		ref := e.file.ReferenceAt(pos)
		if ref == nil || ref.Target == nil {
			return syntax.Node{}, false
		}
		b := ref.Target
		if b.Dotted || b.Dynamic || b.Var == nil || len(b.Var.Defs) != 1 {
			return syntax.Node{}, false
		}
		switch b.Kind {
		case scopes.LetBinding, scopes.RecAttr:
			return b.Value, !b.Value.IsZero()
		case scopes.InheritEntry:
			if from := e.inheritSource(b); !from.IsZero() {
				return e.attribute(from, b.Name)
			}
			// `inherit x;` uses the x outside, so it cannot resolve to itself.
			if pos == b.NameRange.Start {
				return syntax.Node{}, false
			}
			pos = b.NameRange.Start
		default:
			return syntax.Node{}, false
		}
	}
}

// attribute returns the definition of set.name.
func (e *evaluator) attribute(set syntax.Node, name string) (syntax.Node, bool) {
	set = unparen(set)
	if final, ok := e.finalAttrs(set); ok {
		return e.member(final, name)
	}
	set, ok := e.resolve(set)
	if !ok {
		return syntax.Node{}, false
	}
	return e.member(set, name)
}

// member returns what defines name in a literal set.
func (e *evaluator) member(set syntax.Node, name string) (syntax.Node, bool) {
	if e.steps++; e.steps > maxSteps || !isSet(set) {
		return syntax.Node{}, false
	}
	var found syntax.Node // the binding, or the name in an inherit
	for _, entry := range set.Entries() {
		if entry.Kind() == "binding" {
			path := syntax.AttrPathOf(entry.ChildByFieldName("attrpath"))
			names, ok := path.Static()
			if !ok {
				return syntax.Node{}, false
			}
			if names[0] != name {
				continue
			}
			if len(names) > 1 || !found.IsZero() {
				return syntax.Node{}, false
			}
			found = entry
			continue
		}
		for _, attr := range entry.ChildByFieldName("attrs").NamedChildren() {
			inherited, ok := syntax.StaticName(attr)
			if !ok {
				return syntax.Node{}, false
			}
			if inherited != name {
				continue
			}
			if !found.IsZero() {
				return syntax.Node{}, false
			}
			found = attr
		}
	}
	switch {
	case found.IsZero():
		return syntax.Node{}, false
	case found.Kind() == "binding":
		return found.ChildByFieldName("expression"), true
	}
	entry := found
	for entry.Kind() != "inherit" && entry.Kind() != "inherit_from" {
		entry = entry.Parent()
	}
	if entry.Kind() == "inherit_from" {
		return e.attribute(entry.ChildByFieldName("expression"), name)
	}
	return e.variable(found.Range().Start)
}

// finalAttrs returns the set n stands for when n is the argument in
// `mkDerivation (finalAttrs: { ... })` or a builder that works the same way.
func (e *evaluator) finalAttrs(n syntax.Node) (syntax.Node, bool) {
	if n.Kind() != "variable_expression" {
		return syntax.Node{}, false
	}
	ref := e.file.ReferenceAt(n.Range().Start)
	if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.Param {
		return syntax.Node{}, false
	}
	function := nodesAt(e.tree, e.tree.OffsetAt(ref.Target.NameRange.Start))[0]
	for !function.IsZero() && function.Kind() != "function_expression" {
		function = function.Parent()
	}
	if function.IsZero() {
		return syntax.Node{}, false
	}
	call := function.Parent()
	for call.Kind() == "parenthesized_expression" {
		call = call.Parent()
	}
	callee, argument, ok := syntax.Application(call)
	if !ok || unparen(argument) != function {
		return syntax.Node{}, false
	}
	if name := lastName(callee); name != "mkDerivation" && !strings.HasPrefix(name, "build") {
		return syntax.Node{}, false
	}
	body := syntax.Unwrap(function.ChildByFieldName("body"))
	return body, isSet(body)
}

func unparen(n syntax.Node) syntax.Node {
	for n.Kind() == "parenthesized_expression" {
		n = n.ChildByFieldName("expression")
	}
	return n
}

func isSet(n syntax.Node) bool {
	return n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression"
}

// arguments reads the arguments of one call. The first one that cannot be used
// sets failed, so the callers need not check each.
type arguments struct {
	*evaluator
	set    syntax.Node
	names  map[string]bool
	hash   HashField
	failed bool
}

func (a *arguments) has(name string) bool { return a.names[name] }

func (a *arguments) check(ok bool) { a.failed = a.failed || !ok }

func (a *arguments) required(name string) string {
	node, ok := a.member(a.set, name)
	a.check(ok)
	if !ok {
		return ""
	}
	value, ok := a.text(node)
	a.check(ok && value != "")
	return value
}

func (a *arguments) optional(name, otherwise string) string {
	if !a.has(name) {
		return otherwise
	}
	return a.required(name)
}

func (a *arguments) name(name string) string {
	value := a.required(name)
	a.check(isName(value))
	return value
}

func (a *arguments) host(name, otherwise string) string {
	value := a.optional(name, otherwise)
	a.check(isHost(value))
	return value
}

// revision returns rev, or tag after tagPrefix.
func (a *arguments) revision(tagPrefix string) string {
	a.check(a.has("rev") != a.has("tag"))
	if a.failed {
		return ""
	}
	name, prefix := "rev", ""
	if a.has("tag") {
		name, prefix = "tag", tagPrefix
	}
	value := a.required(name)
	a.check(isRevision(value))
	return prefix + value
}

// address returns url, or the first of urls. The others are mirrors.
func (a *arguments) address() string {
	a.check(a.has("url") != a.has("urls"))
	if a.failed {
		return ""
	}
	if a.has("url") {
		return a.required("url")
	}
	node, ok := a.member(a.set, "urls")
	if ok {
		node, ok = a.resolve(node)
	}
	if !ok || node.Kind() != "list_expression" || len(node.NamedChildren()) == 0 {
		a.failed = true
		return ""
	}
	value, ok := a.text(node.NamedChildren()[0])
	a.check(ok)
	return value
}

// isLiteral reports whether the argument is written as one of values. Variables
// are not followed.
func (a *arguments) isLiteral(name string, values ...string) bool {
	node, ok := a.member(a.set, name)
	if !ok {
		return false
	}
	node = unparen(node)
	text := node.Text()
	switch node.Kind() {
	case "variable_expression":
		ref := a.file.ReferenceAt(node.Range().Start)
		if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.Builtin {
			return false
		}
	case "list_expression":
		if len(node.NamedChildren()) > 0 {
			return false
		}
		text = "[]"
	case "string_expression":
	default:
		return false
	}
	return slices.Contains(values, text)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// only reports whether s has nothing but letters, digits and extra.
func only(s, extra string) bool {
	for i := range len(s) {
		if !isAlnum(s[i]) && strings.IndexByte(extra, s[i]) < 0 {
			return false
		}
	}
	return s != ""
}

// isName accepts the name of a user or repository.
func isName(s string) bool {
	return only(s, "._-") && s[0] != '-' && s != "." && !strings.Contains(s, "..")
}

func isHost(s string) bool { return only(s, ".-:") && isAlnum(s[0]) }

// isRevision accepts a commit, tag or full reference. What is left out is legal
// in a tag but would need escaping in an address.
func isRevision(s string) bool {
	return only(s, "._-+/@=,") && isAlnum(s[0]) && !strings.Contains(s, "..") && !strings.Contains(s, "//") &&
		!strings.HasSuffix(s, "/")
}

func isCommit(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

func isSafeURL(s string) bool {
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return false
	}
	for i := range len(s) {
		if s[i] <= ' ' || s[i] >= 0x7f || strings.IndexByte("\"'<>\\^`{|}[]", s[i]) >= 0 {
			return false
		}
	}
	u, err := url.Parse(s)
	return err == nil && u.User == nil && isHost(u.Host) && u.Fragment == "" && !strings.Contains(s, "#")
}
