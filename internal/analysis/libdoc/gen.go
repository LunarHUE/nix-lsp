//go:build ignore

// gen writes index.txt, docs.bin and LICENSE.nixpkgs from a nixpkgs checkout.
//
//	go run gen.go /path/to/nixpkgs
//
// It reads lib as syntax and never evaluates it. A small walker follows the parts
// lib is made of: sets, let, inherit, imports and calls of functions in lib. What
// it cannot follow has no arguments in the table.
package main

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// maxDepth bounds the names in a path: lib.systems.inspect.patterns has three.
const maxDepth = 3

// skipped are sets of data with thousands of names that change every day.
var skipped = map[string]bool{"maintainers": true, "teams": true}

// scope maps names to values that are read when needed.
type scope struct {
	names  map[string]*value
	with   *value
	parent *scope
}

// value is an expression with the names around it, or a set of values.
type value struct {
	node syntax.Node
	env  *scope
	file string
	// from, when set, finds the value instead: an inherited name.
	from func() *value
	// doc is the comment above the binding.
	doc string

	done    bool
	attrs   map[string]*value // set when the value is a set
	fn      syntax.Node       // set when it is a function in lib
	builtin string            // set when it is a builtin, or "builtins"
	args    []*value          // the arguments a builtin got so far
	// fallback is set when lib has its own version for a Nix without the builtin.
	fallback bool
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		log.Fatal("usage: go run gen.go /path/to/nixpkgs")
	}
	root := os.Args[1]
	v := load(filepath.Join(root, "lib", "default.nix"))
	if v.attrs == nil {
		log.Fatal("lib/default.nix has an unknown form")
	}
	t := &table{places: make(map[string]string), names: make(map[string]string)}
	// Name each function after the set that its file makes: strings.join, not join.
	for _, name := range sortedNames(v.attrs) {
		set := v.attribute(name)
		for _, inner := range sortedNames(set.attrs) {
			if c := set.attribute(inner); c.file == set.file && t.names[c.key()] == "" {
				t.names[c.key()] = name + "." + inner
			}
		}
	}
	t.add(nil, v)
	sort.Strings(t.index)
	must(os.WriteFile("index.txt", []byte(strings.Join(t.index, "")), 0o644))
	must(os.WriteFile("docs.bin", t.docs.Bytes(), 0o644))
	license, err := os.ReadFile(filepath.Join(root, "COPYING"))
	must(err)
	must(os.WriteFile("LICENSE.nixpkgs", license, 0o644))
	fmt.Println(t.stats())
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

type table struct {
	index []string
	docs  bytes.Buffer
	// places holds where each value is in docs, and names what to call it.
	places, names                         map[string]string
	functions, distinct, typed, described int
	sets, others, builtins                int
}

func (t *table) stats() string {
	return fmt.Sprintf("%d functions (%d distinct, %d with a type, %d with documentation), %d builtins, %d sets, %d other values, index %d bytes, docs %d bytes",
		t.functions, t.distinct, t.typed, t.described, t.builtins, t.sets, t.others, len(strings.Join(t.index, "")), t.docs.Len())
}

// add writes the attributes of v, which is at path.
func (t *table) add(path []string, v *value) {
	v.force()
	for _, name := range sortedNames(v.attrs) {
		if strings.HasPrefix(name, "_") || len(path) == 0 && skipped[name] || !syntax.IsPlainAttr(name) {
			continue
		}
		child := v.attribute(name)
		at := append(slices.Clone(path), name)
		key := strings.Join(at, ".")
		f := child.signature()
		if child.builtin != "" && len(child.args) == 0 && len(f.Params) == 0 {
			t.builtins++
			line := key + " b " + child.builtin
			if child.fallback {
				line += " fallback"
			}
			t.index = append(t.index, line+"\n")
			continue
		}
		kind := "v"
		switch {
		case len(f.Params) > 0:
			kind = "f"
			t.functions++
		case child.attrs != nil && child.attrs["_type"] == nil:
			kind = "s"
			t.sets++
		default:
			t.others++
		}
		where, ok := t.places[child.key()]
		if !ok {
			where = t.write(key, child, f)
			t.places[child.key()] = where
			if kind == "f" {
				t.distinct++
				if f.Type != "" {
					t.typed++
				}
				if f.Doc != "" {
					t.described++
				}
			}
		}
		t.index = append(t.index, strings.TrimSpace(key+" "+kind+" "+where)+"\n")
		if kind == "s" && len(at) < maxDepth && (len(at) == 1 || child.hasFunction()) {
			t.add(at, child)
		}
	}
}

// key tells values apart. Two names for one definition have the same key.
func (v *value) key() string { return fmt.Sprint(v.file, v.node.StartByte(), v.doc) }

func (v *value) hasFunction() bool {
	for name := range v.attrs {
		if !v.attribute(name).fn.IsZero() {
			return true
		}
	}
	return false
}

// write adds the entry of v to the documents and returns its place.
func (t *table) write(name string, v *value, f *signature.Function) string {
	if f.Doc == "" && f.Type == "" && len(f.Params) == 0 {
		return ""
	}
	if better := t.names[v.key()]; better != "" {
		name = better
	}
	record := libdoc.Record{Name: "lib." + name, Head: v.head(f), Type: f.Type, Doc: f.Doc}
	start := t.docs.Len()
	w, err := flate.NewWriterDict(&t.docs, flate.BestCompression, libdoc.Dictionary())
	must(err)
	_, err = w.Write([]byte(record.Encode()))
	must(err)
	must(w.Close())
	return fmt.Sprintf("%d %d", start, t.docs.Len()-start)
}

// signature reads the arguments and documentation of v.
func (v *value) signature() *signature.Function {
	f := signature.FromNode(v.fn)
	if f == nil {
		f = &signature.Function{}
	}
	doc := v.doc
	if doc == "" {
		doc = f.Doc
	}
	doc = clean(doc)
	f.Type = ""
	f.SetDoc(doc)
	f.Doc = withoutType(doc)
	// A definition such as `toLower = replaceChars a b;` leaves out arguments that
	// the documentation lists.
	if v.attrs == nil {
		names := inputNames(doc)
		matches := len(names) > len(f.Params)
		for i, p := range f.Params {
			matches = matches && !p.Pattern && p.Name == names[i]
		}
		if matches {
			for _, name := range names[len(f.Params):] {
				f.Params = append(f.Params, signature.Param{Name: name})
			}
		}
	}
	return f
}

// head returns the function header in Nix, with the comments of the source.
func (v *value) head(f *signature.Function) string {
	head := ""
	i := 0
	for n := v.fn; n.Kind() == "function_expression"; n = syntax.Unwrap(n.ChildByFieldName("body")) {
		formals := n.ChildByFieldName("formals").Text()
		universal := n.ChildByFieldName("universal").Text()
		if formals != "" && universal != "" {
			formals += "@"
		}
		head += formals + universal + ": "
		i++
	}
	for ; i < len(f.Params); i++ {
		head += f.Params[i].Name + ": "
	}
	return head
}

var topInput = regexp.MustCompile("^`([a-zA-Z_][a-zA-Z0-9_'-]*)`(?: \\(.*\\))?$")

// inputNames returns the arguments below `# Inputs`, in order. Names that are
// indented belong to a set.
func inputNames(doc string) []string {
	known := signature.Inputs(doc)
	var names []string
	_, rest, _ := strings.Cut(doc, "# Inputs\n")
	for line := range strings.SplitSeq(rest, "\n") {
		if strings.HasPrefix(line, "# ") {
			break
		}
		if m := topInput.FindStringSubmatch(line); m != nil && known[m[1]] != "" && !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

var (
	fence      = regexp.MustCompile(`(?m)^:::.*\n?`)
	anchor     = regexp.MustCompile(`(?m)\[\]\{#[^}\n]*\}| *\{#[^}\n]*\}| *\{\.[a-z]+\}`)
	remark     = regexp.MustCompile(`(?s)<!--.*?-->\n?`)
	localLink  = regexp.MustCompile(`\[([^\]\n]+)\]\(#[^)\n]*\)`)
	role       = regexp.MustCompile("\\{[a-z]+\\}`")
	blankLines = regexp.MustCompile(`\n{3,}`)
	typeText   = regexp.MustCompile("(?s)(^|\n)# Type\n.*?(\n# |$)")
)

// clean removes the markup that only the nixpkgs manual understands.
func clean(doc string) string {
	for _, r := range []*regexp.Regexp{remark, fence, anchor} {
		doc = r.ReplaceAllString(doc, "")
	}
	doc = localLink.ReplaceAllString(doc, "$1")
	doc = role.ReplaceAllString(doc, "`")
	return strings.TrimSpace(blankLines.ReplaceAllString(doc, "\n\n"))
}

func withoutType(doc string) string {
	return strings.TrimSpace(typeText.ReplaceAllString(doc, "$2"))
}

func sortedNames(m map[string]*value) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// load reads a file. Values of a file are shared, so that two paths to one
// function lead to the same value.
var loaded = make(map[string]*value)

func load(file string) *value {
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = filepath.Join(file, "default.nix")
	}
	if v := loaded[file]; v != nil {
		return v
	}
	v := &value{file: file}
	loaded[file] = v
	content, err := os.ReadFile(file)
	if err != nil {
		v.done = true
		return v
	}
	if strings.HasSuffix(file, ".json") {
		v.done = true
		var data map[string]json.RawMessage
		if json.Unmarshal(content, &data) == nil {
			v.attrs = make(map[string]*value)
			for name := range data {
				v.attrs[name] = &value{file: file, done: true}
			}
		}
		return v
	}
	tree, err := syntax.Parse(content)
	must(err)
	v.node, v.env = tree.Body(), &scope{}
	v.force()
	return v
}

// fuel bounds nested calls, which recursive functions never leave.
var fuel = 60

// force finds out what v is.
func (v *value) force() {
	if v.done {
		return
	}
	v.done = true
	if fuel == 0 {
		return
	}
	fuel--
	defer func() { fuel++ }()
	var r *value
	if v.from != nil {
		r = v.from()
	} else {
		r = v.read(v.node, v.env)
	}
	if r == nil {
		return
	}
	v.attrs, v.fn, v.builtin, v.args, v.fallback = r.attrs, r.fn, r.builtin, r.args, r.fallback
	v.env, v.file, v.node = r.env, r.file, r.node
	if v.doc == "" {
		v.doc = r.doc
	}
}

// read returns the value of node.
func (v *value) read(node syntax.Node, env *scope) *value {
	r := &value{node: node, env: env, file: v.file, done: true}
	sub := func(n syntax.Node) *value {
		c := &value{node: n, env: env, file: v.file}
		c.force()
		return c
	}
	switch node.Kind() {
	case "parenthesized_expression":
		return sub(node.ChildByFieldName("expression"))
	case "function_expression":
		r.fn = node
	case "attrset_expression":
		r.attrs = make(map[string]*value)
		v.bind(r.attrs, node, env, env)
	case "rec_attrset_expression":
		r.attrs = make(map[string]*value)
		v.bind(r.attrs, node, &scope{names: r.attrs, parent: env}, env)
	case "let_expression":
		names := make(map[string]*value)
		inner := &scope{names: names, parent: env}
		v.bind(names, node, inner, env)
		c := &value{node: node.ChildByFieldName("body"), env: inner, file: v.file}
		c.force()
		return c
	case "with_expression":
		inner := &scope{with: sub(node.ChildByFieldName("environment")), parent: env}
		c := &value{node: node.ChildByFieldName("body"), env: inner, file: v.file}
		c.force()
		return c
	case "assert_expression":
		return sub(node.ChildByFieldName("body"))
	case "if_expression":
		if c := sub(node.ChildByFieldName("consequence")); !c.fn.IsZero() || c.attrs != nil {
			return c
		}
		return sub(node.ChildByFieldName("alternative"))
	case "variable_expression":
		if c := env.lookup(node.Text()); c != nil {
			return c
		}
	case "select_expression":
		c := sub(node.ChildByFieldName("expression"))
		path, ok := syntax.StaticPath(node.ChildByFieldName("attrpath"))
		if !ok {
			return r
		}
		for _, name := range path {
			if c = c.attribute(name); c == nil {
				if other := node.ChildByFieldName("default"); !other.IsZero() {
					return sub(other)
				}
				return r
			}
		}
		if c.builtin != "" && !node.ChildByFieldName("default").IsZero() {
			return &value{builtin: c.builtin, fallback: true, done: true}
		}
		return c
	case "binary_expression":
		if node.ChildByFieldName("operator").Text() != "//" {
			break
		}
		left, right := sub(node.ChildByFieldName("left")), sub(node.ChildByFieldName("right"))
		r.attrs = make(map[string]*value)
		for _, side := range []*value{left, right} {
			for name, c := range side.attrs {
				r.attrs[name] = c
			}
		}
	case "path_expression":
		r.file = filepath.Join(filepath.Dir(v.file), node.Text())
	case "apply_expression":
		argument := &value{node: node.ChildByFieldName("argument"), env: env, file: v.file}
		return v.apply(sub(node.ChildByFieldName("function")), argument, node)
	}
	return r
}

// apply returns the value of f applied to argument.
func (v *value) apply(f, argument *value, node syntax.Node) *value {
	r := &value{node: node, env: v.env, file: v.file, done: true}
	if f.builtin != "" {
		r.builtin, r.args = f.builtin, append(slices.Clone(f.args), argument)
		switch {
		case r.builtin == "import" && len(r.args) == 1:
			argument.force()
			path := argument.node
			if path.Kind() != "path_expression" {
				return &value{done: true}
			}
			return load(filepath.Join(filepath.Dir(argument.file), path.Text()))
		case r.builtin == "fromJSON":
			argument.force()
			if argument.builtin != "readFile" || len(argument.args) != 1 {
				return r
			}
			path := argument.args[0]
			path.force()
			if path.node.Kind() == "path_expression" {
				return load(filepath.Join(filepath.Dir(path.file), path.node.Text()))
			}
		case r.builtin == "mapAttrs" && len(r.args) == 2:
			argument.force()
			r.attrs, r.builtin, r.args = argument.attrs, "", nil
		}
		return r
	}
	if f.fn.IsZero() {
		return r
	}
	names := make(map[string]*value)
	inner := &scope{names: names, parent: f.env}
	if name := f.fn.ChildByFieldName("universal"); !name.IsZero() {
		names[name.Text()] = argument
	}
	for _, formal := range f.fn.ChildByFieldName("formals").NamedChildren() {
		if formal.Kind() != "formal" {
			continue
		}
		name := formal.ChildByFieldName("name").Text()
		argument.force()
		if c := argument.attrs[name]; c != nil {
			names[name] = c
		} else if other := formal.ChildByFieldName("default"); !other.IsZero() {
			names[name] = &value{node: other, env: inner, file: f.file}
		} else {
			names[name] = &value{done: true}
		}
	}
	c := &value{node: f.fn.ChildByFieldName("body"), env: inner, file: f.file}
	c.force()
	return c
}

func (v *value) attribute(name string) *value {
	v.force()
	if v.builtin == "builtins" {
		return &value{builtin: name, done: true}
	}
	c := v.attrs[name]
	if c != nil {
		c.force()
	}
	return c
}

func (s *scope) lookup(name string) *value {
	for at := s; at != nil; at = at.parent {
		if c := at.names[name]; c != nil {
			c.force()
			return c
		}
	}
	if _, _, ok := (dialect.Dialect{}).Global(name); ok {
		return &value{builtin: name, done: true}
	}
	for at := s; at != nil; at = at.parent {
		if at.with != nil {
			if c := at.with.attribute(name); c != nil {
				return c
			}
		}
	}
	return nil
}

// bind adds the bindings of node to names. Values see env, and plain inherits see
// outer.
func (v *value) bind(names map[string]*value, node syntax.Node, env, outer *scope) {
	for _, set := range node.NamedChildren() {
		if set.Kind() != "binding_set" {
			continue
		}
		for _, entry := range set.NamedChildren() {
			switch entry.Kind() {
			case "binding":
				path, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
				if !ok {
					continue
				}
				at := names
				for _, name := range path[:len(path)-1] {
					group := at[name]
					if group == nil || group.attrs == nil {
						group = &value{done: true, attrs: make(map[string]*value), file: v.file}
						at[name] = group
					}
					at = group.attrs
				}
				expression := entry.ChildByFieldName("expression")
				at[path[len(path)-1]] = &value{node: expression, env: env, file: v.file, doc: signature.DocAbove(expression)}
			case "inherit":
				for _, attr := range inherited(entry) {
					if name, ok := syntax.StaticName(attr); ok {
						names[name] = &value{from: func() *value { return outer.lookup(name) }}
					}
				}
			case "inherit_from":
				from := &value{node: entry.ChildByFieldName("expression"), env: env, file: v.file}
				for _, attr := range inherited(entry) {
					if name, ok := syntax.StaticName(attr); ok {
						names[name] = &value{from: func() *value { return from.attribute(name) }}
					}
				}
			}
		}
	}
}

func inherited(entry syntax.Node) []syntax.Node {
	return entry.ChildByFieldName("attrs").NamedChildren()
}
