// Package scriptpath works out which package each command of a shell script in Nix code
// comes from, and finds the commands that no package gives. It covers the scripts of
// writeShellApplication and of systemd services, whose Nix code lists the packages.
//
// It stays silent about a missing command unless it has read the whole list, knows every
// program of every package in it, and has read the whole script.
package scriptpath

import (
	"bytes"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeMissingCommand is on a command that none of the packages in the list has.
const CodeMissingCommand = "missing-command"

// scriptOptions are the options of a service that hold a script.
var scriptOptions = []string{"script", "preStart", "postStart", "preStop", "postStop", "reload"}

// defaultPath are the packages that NixOS puts behind the path of each service.
var defaultPath = []string{"coreutils", "findutils", "gnugrep", "gnused", "systemd"}

// entry is a package in a list.
type entry struct {
	// name is its path below nixpkgs, or "" if it is something else.
	name string
	node syntax.Node // zero for one that NixOS adds
	// plain says that it is certainly the package of that name in nixpkgs, unless an
	// overlay replaces it.
	plain bool
}

// list is what a script has on its PATH.
type list struct {
	option  string // runtimeInputs or path
	entries []entry
	// complete says that nothing in this file can add another entry.
	complete bool
	// ordered says that the entries are searched in this order.
	ordered bool
	// inherits says that the PATH of the caller comes after the entries.
	inherits bool
	// service is the one whose path it is, or "".
	service string
}

// Applies reports whether a file can have a script that this package covers. It only looks
// at the text.
func Applies(content []byte) bool {
	return bytes.Contains(content, []byte("writeShellApplication")) ||
		bytes.Contains(content, []byte("services")) && bytes.Contains(content, []byte("systemd"))
}

// reader reads the lists of one file.
type reader struct {
	tree     *syntax.Tree
	file     *scopes.File
	settings *[]Setting // of the services in the file, once something asks
}

// listOf returns the list for a script, or false if nixls does not know which it is.
func (r *reader) listOf(s *shellcode.Script) (list, bool) {
	b, ok := syntax.AsBinding(s.Owner())
	if !ok {
		return list{}, false
	}
	path, ok := syntax.StaticPath(b.AttrPath())
	if !ok {
		return list{}, false
	}
	if path[len(path)-1] == "text" {
		return r.application(s.Owner().Parent())
	}
	if !slices.Contains(scriptOptions, path[len(path)-1]) {
		return list{}, false
	}
	service, ok := mistakes.ServiceOption(r.tree, s.Owner())
	if !ok {
		return list{}, false
	}
	return r.service(service, path[len(path)-1]), true
}

// application reads the arguments of writeShellApplication.
func (r *reader) application(bindings syntax.Node) (list, bool) {
	l := list{option: "runtimeInputs", complete: true, ordered: true, inherits: true}
	for _, n := range bindings.NamedChildren() {
		b, ok := syntax.AsBinding(n)
		if !ok {
			if inheritsAny(n, "runtimeInputs", "inheritPath") {
				return list{}, false
			}
			continue
		}
		path, ok := syntax.StaticPath(b.AttrPath())
		switch {
		case !ok:
			return list{}, false
		case len(path) != 1:
		case path[0] == "runtimeInputs":
			r.read(&l, b.Expression(), 0)
		case path[0] == "inheritPath":
			l.inherits = syntax.Unwrap(b.Expression()).Text() != "false"
		}
	}
	return l, true
}

func inheritsAny(n syntax.Node, names ...string) bool {
	for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
		if name, ok := syntax.StaticName(attr); !ok || slices.Contains(names, name) {
			return true
		}
	}
	return false
}

// service puts together what this file says about a service. option is where the script is.
func (r *reader) service(name, option string) list {
	l := list{option: "path", complete: true, ordered: true, service: name}
	defaults, paths, scripts, runs := true, 0, 0, false
	for _, s := range r.settingsOf() {
		if !s.matches(name) {
			continue
		}
		if s.dynamic || s.value.IsZero() {
			l.complete, l.ordered = false, false
			continue
		}
		switch s.option {
		case "path":
			paths++
			if r.replaced(s.value) {
				defaults, l.complete = false, false
			}
			r.read(&l, s.value, 0)
		case "enableDefaultPath":
			switch syntax.Unwrap(s.value).Text() {
			case "true":
			case "false":
				defaults = false
			default:
				defaults, l.complete = false, false
			}
		case option:
			scripts++
			runs = runs || option == "script"
		case "script", "ExecStart":
			runs = runs || !r.replaced(s.value)
		case "preStart", "postStart", "preStop", "postStop", "reload":
		default: // the environment
			l.complete, l.ordered = false, false
		}
	}
	// Two scripts for one option become one, and the other can define functions. A service
	// that nothing here starts can be one of nixpkgs, with a path of its own.
	if scripts != 1 || !runs {
		l.complete = false
	}
	if paths > 1 {
		l.ordered = false
	}
	if defaults {
		for _, name := range defaultPath {
			l.entries = append(l.entries, entry{name: name, plain: true})
		}
	}
	return l
}

// replaced reports whether value is in a mkForce or the like, so that it takes the place of
// other definitions, or is behind one.
func (r *reader) replaced(value syntax.Node) bool {
	name, args := call(value)
	for depth := 0; name == "mkIf" && len(args) == 2 && depth < maxFollowed; depth++ {
		name, args = call(args[1])
	}
	return name == "mkForce" || name == "mkOverride" || name == "mkDefault" || name == "mkOptionDefault"
}

// maxFollowed bounds how deep read looks.
const maxFollowed = 32

// read adds the elements of a list expression.
func (r *reader) read(l *list, n syntax.Node, depth int) {
	n = syntax.Unwrap(n)
	unknown := func() {
		l.entries = append(l.entries, entry{node: n})
		l.complete = false
	}
	if depth++; depth > maxFollowed || n.IsZero() || n.HasError() {
		unknown()
		return
	}
	switch n.Kind() {
	case "list_expression":
		for _, element := range n.NamedChildren() {
			l.entries = append(l.entries, r.entry(element, 0))
		}
	case "with_expression", "let_expression":
		r.read(l, n.ChildByFieldName("body"), depth)
	case "if_expression":
		r.read(l, n.ChildByFieldName("consequence"), depth)
		r.read(l, n.ChildByFieldName("alternative"), depth)
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() != "++" {
			unknown()
			return
		}
		r.read(l, n.ChildByFieldName("left"), depth)
		r.read(l, n.ChildByFieldName("right"), depth)
	case "variable_expression":
		if value := r.value(n); !value.IsZero() {
			r.read(l, value, depth)
		} else {
			unknown()
		}
	case "apply_expression":
		switch name, args := call(n); {
		case name == "optional" && len(args) == 2:
			l.entries = append(l.entries, r.entry(args[1], 0))
		case (name == "optionals" || name == "mkIf") && len(args) == 2:
			r.read(l, args[1], depth)
		case name == "mkForce" && len(args) == 1:
			r.read(l, args[0], depth)
		case (name == "mkBefore" || name == "mkAfter") && len(args) == 1:
			l.ordered = false
			r.read(l, args[0], depth)
		case name == "mkMerge" && len(args) == 1 && syntax.Unwrap(args[0]).Kind() == "list_expression":
			for _, element := range syntax.Unwrap(args[0]).NamedChildren() {
				r.read(l, element, depth)
			}
		default:
			unknown()
		}
	default:
		unknown()
	}
}

// entry returns the package that an element of a list is.
func (r *reader) entry(n syntax.Node, depth int) entry {
	e := entry{node: n}
	n = syntax.Unwrap(n)
	_, ok := syntax.AsSelectExpr(n)
	if depth > maxFollowed || !ok && n.Kind() != "variable_expression" || n.HasError() || ok && !n.ChildByFieldName("default").IsZero() {
		return e
	}
	if value := r.value(n); !value.IsZero() {
		found := r.entry(value, depth+1)
		found.node = e.node
		return found
	}
	end := r.tree.PositionAt(n.EndByte())
	if name, ok := r.file.PackageNameAt(r.tree, end); ok && name.Range.End == end {
		e.name, e.plain = packages.JoinAttr(name.Path), name.Input == ""
	} else if path, ok := r.file.PackagePath(n); ok && len(path) > 0 {
		e.name = packages.JoinAttr(path) // a parameter that callPackage fills in
	}
	return e
}

// value returns the value of a variable of a let, or zero.
func (r *reader) value(n syntax.Node) syntax.Node {
	if n.Kind() != "variable_expression" {
		return syntax.Node{}
	}
	ref := r.file.ReferenceAt(n.Range().Start)
	if ref == nil || ref.Target == nil || ref.Target.Kind != scopes.LetBinding || ref.Target.Dotted || len(ref.Target.Var.Defs) != 1 {
		return syntax.Node{}
	}
	return ref.Target.Value
}

// call returns the last name of the function in n and its arguments.
func call(n syntax.Node) (name string, args []syntax.Node) {
	n = syntax.Unwrap(n)
	for range maxFollowed {
		a, ok := syntax.AsApply(n)
		if !ok {
			break
		}
		args = append(args, a.Argument())
		n = syntax.Unwrap(a.Function())
	}
	slices.Reverse(args)
	if n.Kind() == "variable_expression" {
		name = n.Text()
	} else if _, ok := syntax.AsSelectExpr(n); ok {
		if path, ok := syntax.StaticPath(n.ChildByFieldName("attrpath")); ok && len(path) > 0 {
			name = path[len(path)-1]
		}
	}
	return name, args
}

// Source says where a command is from.
type Source struct {
	Command, Package string
	Range            syntax.Range // of the command
	// Option is runtimeInputs or path.
	Option string
	// Listed is the element of the list. It is zero when NixOS adds the package.
	Listed syntax.Range
	Added  bool
	// First says that no other package comes before it with the same command.
	First bool
}

// At returns where the command at pos is from.
func At(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (Source, bool) {
	if tree == nil || file == nil || !Applies(tree.Content()) {
		return Source{}, false
	}
	s := shellcode.At(tree, pos)
	if s == nil {
		return Source{}, false
	}
	commands := s.Commands()
	offset := tree.OffsetAt(pos)
	for _, c := range commands.List {
		at, ok := s.Range(c)
		if !ok || offset < tree.OffsetAt(at.Start) || offset > tree.OffsetAt(at.End) {
			continue
		}
		if !commands.Complete || commands.Defined[c.Name] {
			return Source{}, false
		}
		r := &reader{tree: tree, file: file}
		l, ok := r.listOf(s)
		if !ok {
			return Source{}, false
		}
		found, ok := l.find(c.Name)
		found.Range = at
		return found, ok
	}
	return Source{}, false
}

// find returns the first entry that has a command in every release.
func (l list) find(command string) (Source, bool) {
	first := l.ordered
	for _, e := range l.entries {
		programs := packages.ProgramsOf(e.name)
		if programs == nil {
			first = false
			continue
		}
		always, sometimes := programs.Has(command)
		if !always {
			first = first && !sometimes
			continue
		}
		s := Source{Command: command, Package: e.name, Option: l.option, Added: e.node.IsZero(), First: first}
		if !s.Added {
			s.Listed = e.node.Range()
		}
		return s, true
	}
	return Source{}, false
}

// Missing are the commands of one script that no package in its list has.
type Missing struct {
	Findings []diag.Finding
	// Lines are where an ignore comment covers the whole script.
	Lines []int
	// Question is what the other files of the workspace have to answer with no.
	Question Question
}

// Check returns the missing commands of each script in the file at path.
func Check(tree *syntax.Tree, file *scopes.File, path string) []Missing {
	if tree == nil || file == nil || !Applies(tree.Content()) {
		return nil
	}
	r := &reader{tree: tree, file: file}
	var missing []Missing
	for _, s := range shellcode.Find(tree) {
		l, ok := r.listOf(s)
		if !ok || !l.complete || l.inherits {
			continue
		}
		if findings := missingIn(s, l); len(findings) > 0 {
			missing = append(missing, Missing{Findings: findings, Lines: s.Lines(), Question: ask(l, path)})
		}
	}
	return missing
}

func missingIn(s *shellcode.Script, l list) (findings []diag.Finding) {
	var programs []*packages.Programs
	for _, e := range l.entries {
		p := packages.ProgramsOf(e.name)
		if p == nil || !e.plain {
			return nil
		}
		programs = append(programs, p)
	}
	commands := s.Commands()
	if !commands.Complete {
		return nil
	}
	for _, c := range commands.List {
		if commands.Defined[c.Name] || commands.Optional[c.Name] || slices.ContainsFunc(programs, func(p *packages.Programs) bool {
			_, sometimes := p.Has(c.Name)
			return sometimes
		}) {
			continue
		}
		where := "`" + l.option + "`"
		if l.service != "" && len(l.entries) > 0 && l.entries[len(l.entries)-1].node.IsZero() {
			where += ", or among those that NixOS adds,"
		}
		message := "no package in " + where + " has the command `" + c.Name + "`"
		// The programs of a package can change in a release that the table does not have.
		// So there must also be a sign that the command is from somewhere else.
		if providers := packages.Providers(c.Name); len(providers) > 0 {
			message += "; `" + strings.Join(providers, "` and `") + "` "
			if len(providers) == 1 {
				message += "has it"
			} else {
				message += "have it"
			}
		} else if near := misspelled(c.Name, programs); near != "" {
			message += "; did you mean `" + near + "`?"
		} else if !packages.Known(c.Name) {
			continue
		}
		if at, ok := s.Range(c); ok {
			findings = append(findings, diag.New(at, syntax.SeverityWarning, CodeMissingCommand, message))
		}
	}
	return findings
}

// minMisspelled is the shortest command that can be a typing mistake.
const minMisspelled = 4

// misspelled returns the only program that name is one typing mistake away from, or "".
func misspelled(name string, programs []*packages.Programs) string {
	if len(name) < minMisspelled {
		return ""
	}
	var all []string
	for _, p := range programs {
		p.Each(func(program string) {
			if len(program) >= minMisspelled {
				all = append(all, program)
			}
		})
	}
	slices.Sort(all)
	if near := editdist.Nearest(name, slices.Compact(all)); len(near) == 1 {
		return near[0]
	}
	return ""
}
