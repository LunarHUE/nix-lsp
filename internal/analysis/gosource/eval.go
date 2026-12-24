package gosource

import (
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxSteps bounds the work for one build. Lists can double with every name, and
// definitions can go in circles.
const maxSteps = 20000

// value is a string, or a path: text after the parameter name, or after nothing when
// name is nil. Then text is absolute.
type value struct {
	isString bool
	name     *scopes.Binding
	text     string
}

// environment has the arguments of the function calls around an expression.
type environment map[*scopes.Binding]value

// evaluator finds the value of paths and file sets without evaluating the file.
type evaluator struct {
	tree  *syntax.Tree
	file  *scopes.File
	dir   string // of the file
	steps int
	// list is the first list of the file set, where a new entry goes.
	list       syntax.Node
	parameters map[int]*scopes.Binding // of functions, by start byte
}

// step reports whether there is work left to do.
func (e *evaluator) step() bool {
	e.steps++
	return e.steps <= maxSteps
}

// follow returns the expression that n stands for, or the parameter.
func (e *evaluator) follow(n syntax.Node) (syntax.Node, *scopes.Binding, bool) {
	for e.step() {
		n = syntax.Unwrap(n)
		if n.IsZero() || n.HasError() {
			break
		}
		if n.Kind() != "variable_expression" && n.Kind() != "identifier" {
			return n, nil, true
		}
		ref := e.file.ReferenceAt(n.Range().Start)
		for ref != nil && ref.Target != nil && ref.Target.Kind == scopes.InheritEntry && e.step() {
			// `inherit x;` uses the x outside, so it cannot resolve to itself.
			outer := e.file.ReferenceAt(ref.Target.NameRange.Start)
			if outer == ref || !ref.Target.InheritSource().IsZero() {
				return n, nil, false
			}
			ref = outer
		}
		if ref == nil || ref.Target == nil {
			break
		}
		switch b := ref.Target; {
		case b.Kind == scopes.Param || b.Kind == scopes.FormalParam:
			return n, b, true
		case b.Kind != scopes.LetBinding && b.Kind != scopes.RecAttr, b.Dotted, b.Dynamic, b.Var == nil, len(b.Var.Defs) != 1:
			return n, nil, false
		default:
			n = b.Value
		}
	}
	return n, nil, false
}

// value returns the path or string n is.
func (e *evaluator) value(n syntax.Node, env environment) (value, bool) {
	n, parameter, ok := e.follow(n)
	if !ok {
		return value{}, false
	}
	if parameter != nil {
		if v, given := env[parameter]; given {
			return v, true
		}
		return value{name: parameter}, true
	}
	if _, _, isCall := syntax.Application(n); isCall {
		function, args := call(n)
		body, inner, ok := e.enter(function, args, env)
		if !ok {
			return value{}, false
		}
		return e.value(body, inner)
	}
	switch n.Kind() {
	case "string_expression":
		text, ok := e.text(n, "string_fragment", env)
		return value{isString: true, text: text}, ok
	case "path_expression":
		text, ok := e.text(n, "path_fragment", env)
		if !filepath.IsAbs(text) {
			text = filepath.Join(e.dir, filepath.FromSlash(text))
		}
		return value{text: text}, ok
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() != "+" {
			break
		}
		left, ok := e.value(n.ChildByFieldName("left"), env)
		if !ok {
			break
		}
		right, ok := e.value(n.ChildByFieldName("right"), env)
		if !ok || !right.isString {
			break
		}
		left.text += right.text
		return left, true
	}
	return value{}, false
}

// text joins the parts of a string or a path. An escape is not worth reading here.
func (e *evaluator) text(n syntax.Node, fragment string, env environment) (string, bool) {
	var text strings.Builder
	for _, part := range n.NamedChildrenWithComments() {
		switch part.Kind() {
		case fragment:
			text.WriteString(part.Text())
		case "interpolation":
			v, ok := e.value(part.ChildByFieldName("expression"), env)
			if !ok || !v.isString {
				return "", false
			}
			text.WriteString(v.text)
		default:
			return "", false
		}
	}
	return text.String(), !strings.ContainsAny(text.String(), "\r\n")
}

// call splits a function call into the function and its arguments.
func call(n syntax.Node) (function syntax.Node, args []syntax.Node) {
	for {
		f, argument, ok := syntax.Application(syntax.Unwrap(n))
		if !ok {
			slices.Reverse(args)
			return n, args
		}
		n, args = f, append(args, argument)
	}
}

// enter returns the body of a function with one plain parameter, and the environment
// for it.
func (e *evaluator) enter(function syntax.Node, args []syntax.Node, env environment) (syntax.Node, environment, bool) {
	if len(args) != 1 {
		return syntax.Node{}, nil, false
	}
	argument, ok := e.value(args[0], env)
	if !ok {
		return syntax.Node{}, nil, false
	}
	return e.enterWith(function, argument, env)
}

func (e *evaluator) enterWith(function syntax.Node, argument value, env environment) (syntax.Node, environment, bool) {
	function, parameter, ok := e.follow(function)
	if !ok || parameter != nil {
		return syntax.Node{}, nil, false
	}
	if parameter = e.parameter(function); parameter == nil {
		return syntax.Node{}, nil, false
	}
	inner := maps.Clone(env)
	if inner == nil {
		inner = environment{}
	}
	inner[parameter] = argument
	return function.ChildByFieldName("body"), inner, true
}

// parameter returns the parameter of a function like `x: body`, or nil.
func (e *evaluator) parameter(function syntax.Node) *scopes.Binding {
	name := function.ChildByFieldName("universal")
	if function.Kind() != "function_expression" || name.IsZero() || !function.ChildByFieldName("formals").IsZero() {
		return nil
	}
	b, known := e.parameters[function.StartByte()]
	if !known {
		if e.parameters == nil {
			e.parameters = map[int]*scopes.Binding{}
		}
		b = e.file.BindingAt(name.Range().Start)
		e.parameters[function.StartByte()] = b
	}
	return b
}

// fileset returns the file set n is.
func (e *evaluator) fileset(n syntax.Node, env environment) (*fileSet, bool) {
	n, parameter, ok := e.follow(n)
	if !ok {
		return nil, false
	}
	if _, _, isCall := syntax.Application(n); !isCall || parameter != nil {
		v, ok := e.value(n, env)
		return &fileSet{at: v}, ok && !v.isString
	}
	function, args := call(n)
	name, isLib := e.file.LibPath(function)
	if !isLib {
		body, inner, ok := e.enter(function, args, env)
		if !ok {
			return nil, false
		}
		return e.fileset(body, inner)
	}
	if len(name) != 2 || name[0] != "fileset" {
		return nil, false
	}
	switch {
	case name[1] == "unions" && len(args) == 1:
		s := &fileSet{kind: union}
		return s, e.union(s, args[0], env)
	case name[1] == "union" && len(args) == 2:
		return e.pair(union, args, env)
	case name[1] == "difference" && len(args) == 2:
		return e.pair(difference, args, env)
	case name[1] == "maybeMissing" && len(args) == 1:
		v, ok := e.value(args[0], env)
		return &fileSet{at: v, optional: true}, ok && !v.isString
	case name[1] == "fileFilter" && len(args) == 2:
		s, ok := e.fileset(args[1], env)
		return &fileSet{kind: filtered, parts: []*fileSet{s}, keeps: e.predicate(args[0])}, ok
	}
	return nil, false
}

func (e *evaluator) pair(kind setKind, args []syntax.Node, env environment) (*fileSet, bool) {
	left, ok := e.fileset(args[0], env)
	if !ok {
		return nil, false
	}
	right, ok := e.fileset(args[1], env)
	return &fileSet{kind: kind, parts: []*fileSet{left, right}}, ok
}

// union adds the elements of a list to s.
func (e *evaluator) union(s *fileSet, list syntax.Node, env environment) bool {
	n, parameter, ok := e.follow(list)
	if !ok || parameter != nil {
		return false
	}
	if n.Kind() == "binary_expression" && n.ChildByFieldName("operator").Text() == "++" {
		return e.union(s, n.ChildByFieldName("left"), env) && e.union(s, n.ChildByFieldName("right"), env)
	}
	if n.Kind() != "list_expression" {
		return false
	}
	if e.list.IsZero() && len(env) == 0 {
		e.list = n
	}
	for _, element := range n.NamedChildren() {
		part, ok := e.fileset(element, env)
		if !ok {
			return false
		}
		s.parts = append(s.parts, part)
	}
	return true
}

// answer is what is known about a file: whether it is in a set, or a filter keeps it.
type answer int

const (
	no answer = iota
	maybe
	yes
)

func not(a answer) answer { return yes - a }

func answerOf(b bool) answer {
	if b {
		return yes
	}
	return no
}

type setKind int

const (
	leaf setKind = iota
	union
	difference
	filtered
)

// fileSet is a value of lib.fileset.
type fileSet struct {
	kind     setKind
	parts    []*fileSet
	keeps    func(name string) answer // of a filtered set
	at       value                    // of a leaf
	optional bool                     // whether the path of a leaf may be missing
	rel      string                   // the path of a leaf relative to the root, set by place
}

// leaves appends the paths in s to all.
func (s *fileSet) leaves(all []value) []value {
	if s.kind == leaf {
		return append(all, s.at)
	}
	for _, part := range s.parts {
		all = part.leaves(all)
	}
	return all
}

// place finds the paths of s below the root of b, and reports whether that is possible
// and all of them exist.
func (s *fileSet) place(b *goBuild, exists func(rel string) bool) bool {
	for _, part := range s.parts {
		if !part.place(b, exists) {
			return false
		}
	}
	if s.kind != leaf {
		return true
	}
	if s.at.name == nil {
		var inside bool
		if s.rel, inside = below(b.dir, s.at.text); !inside {
			return false
		}
	} else {
		// The text after a parameter is relative to it only behind a slash.
		if s.at.name != b.root.name || s.at.text != "" && s.at.text[0] != '/' || slices.Contains(strings.Split(s.at.text, "/"), "..") {
			return false
		}
		s.rel = path.Clean("." + s.at.text)
	}
	return s.optional || exists(s.rel)
}

// has reports whether the file rel is in s.
func (s *fileSet) has(rel string) answer {
	switch s.kind {
	case union:
		found := no
		for _, part := range s.parts {
			if found = max(found, part.has(rel)); found == yes {
				break
			}
		}
		return found
	case difference:
		return min(s.parts[0].has(rel), not(s.parts[1].has(rel)))
	case filtered:
		if in := s.parts[0].has(rel); in != no {
			return min(in, s.keeps(path.Base(rel)))
		}
		return no
	}
	return answerOf(s.rel == "." || s.rel == rel || strings.HasPrefix(rel, s.rel+"/"))
}

// predicate returns what the function of a fileFilter says about a regular file, by
// name. It is maybe where the function does something else than compare names.
func (e *evaluator) predicate(function syntax.Node) func(name string) answer {
	function, _, ok := e.follow(function)
	file := e.parameter(function)
	if !ok || file == nil {
		return func(string) answer { return maybe }
	}
	known := map[string]answer{}
	return func(name string) answer {
		kept, ok := known[name]
		if !ok {
			kept = e.keeps(function.ChildByFieldName("body"), file, name)
			known[name] = kept
		}
		return kept
	}
}

// keeps evaluates a condition on file, the parameter that stands for a file called name.
func (e *evaluator) keeps(n syntax.Node, file *scopes.Binding, name string) answer {
	n = syntax.Unwrap(n)
	if !e.step() {
		return maybe
	}
	left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
	switch n.ChildByFieldName("operator").Text() {
	case "!":
		return not(e.keeps(n.ChildByFieldName("argument"), file, name))
	case "&&":
		return min(e.keeps(left, file, name), e.keeps(right, file, name))
	case "||":
		return max(e.keeps(left, file, name), e.keeps(right, file, name))
	case "==", "!=":
		a, okA := e.word(left, file, name)
		b, okB := e.word(right, file, name)
		if !okA || !okB {
			return maybe
		}
		return answerOf((a == b) == (n.ChildByFieldName("operator").Text() == "=="))
	}
	if n.Kind() == "variable_expression" {
		if ref := e.file.ReferenceAt(n.Range().Start); ref != nil && ref.Target != nil && ref.Target.Kind == scopes.Builtin && ref.Name == "true" {
			return yes
		} else if ref != nil && ref.Target != nil && ref.Target.Kind == scopes.Builtin && ref.Name == "false" {
			return no
		}
		return maybe
	}
	function, args := call(n)
	var words []string
	for _, arg := range args {
		word, ok := e.word(arg, file, name)
		if !ok {
			return maybe
		}
		words = append(words, word)
	}
	if e.attribute(function, file) == "hasExt" && len(words) == 1 {
		return answerOf(strings.HasSuffix(name, "."+words[0]))
	}
	lib, ok := e.file.LibPath(function)
	if ok && len(lib) == 2 && lib[0] == "strings" {
		lib = lib[1:]
	}
	if !ok || len(lib) != 1 || len(words) != 2 {
		return maybe
	}
	switch lib[0] {
	case "hasSuffix":
		return answerOf(strings.HasSuffix(words[1], words[0]))
	case "hasPrefix":
		return answerOf(strings.HasPrefix(words[1], words[0]))
	case "hasInfix":
		return answerOf(strings.Contains(words[1], words[0]))
	}
	return maybe
}

// word returns a string in a condition on file.
func (e *evaluator) word(n syntax.Node, file *scopes.Binding, name string) (string, bool) {
	n = syntax.Unwrap(n)
	switch e.attribute(n, file) {
	case "name":
		return name, true
	case "type":
		return "regular", true
	}
	return syntax.StaticName(n)
}

// attribute returns a for `file.a`, and "" for anything else.
func (e *evaluator) attribute(n syntax.Node, file *scopes.Binding) string {
	n = syntax.Unwrap(n)
	attrs := n.ChildByFieldName("attrpath")
	if attrs.IsZero() || len(attrs.NamedChildren()) != 1 || !n.ChildByFieldName("default").IsZero() {
		return ""
	}
	name, ok := scopes.NameAt(e.tree, attrs.Range().Start)
	if !ok || len(name.Path) != 1 || name.Base.Kind() != "variable_expression" {
		return ""
	}
	if ref := e.file.ReferenceAt(name.Base.Range().Start); ref == nil || ref.Target != file {
		return ""
	}
	return name.Path[0]
}
