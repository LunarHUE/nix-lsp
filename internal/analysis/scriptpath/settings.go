package scriptpath

import (
	"bytes"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// settings.go finds what the files of a workspace set on systemd services that can change
// what a script finds. Options merge across modules, so any file can add a package to the
// path of a service. A place that nixls cannot read counts as one that does.

// Setting is one place that can change the PATH or the scripts of a service.
type Setting struct {
	// prefix and suffix are around the computed part of the name of the service. Without
	// one, prefix is the name.
	prefix, suffix string
	dynamic        bool
	option         string
	value          syntax.Node // zero if it is not known
}

func (s Setting) matches(service string) bool {
	if !s.dynamic {
		return s.prefix == service
	}
	return len(service) >= len(s.prefix)+len(s.suffix) && strings.HasPrefix(service, s.prefix) && strings.HasSuffix(service, s.suffix)
}

// relevant are the options of a service that matter here. The rest never change what a
// script finds.
var relevant = map[string]bool{
	"path": true, "enableDefaultPath": true, "environment": true, "serviceConfig": true, "imports": true,
	"script": true, "preStart": true, "postStart": true, "preStop": true, "postStop": true, "reload": true,
}

// environmentOptions are the settings of systemd that can set PATH.
var environmentOptions = []string{"Environment", "EnvironmentFile", "PassEnvironment", "UnsetEnvironment", "ExecSearchPath", "ExecStart"}

func (r *reader) settingsOf() []Setting {
	if r.settings == nil {
		found := []Setting{}
		r.tree.Walk(func(n syntax.Node) bool {
			if b, ok := syntax.AsBinding(n); ok {
				// A declaration sets nothing.
				if name, _ := syntax.StaticName(b.AttrPath().NamedChildren()[0]); name == "options" {
					return false
				}
				if names, ok := belowServices(b); ok {
					r.services(&found, names, b.Expression(), 0)
				}
			}
			return true
		})
		r.settings = &found
	}
	return *r.settings
}

// belowServices returns the names after `systemd.services` in the path of a binding. It
// also accepts `systemd = x`, where x is no set in this file, with no names.
func belowServices(b syntax.Binding) (names []syntax.Node, ok bool) {
	segments := b.AttrPath().NamedChildren()
	name := func(i int) string {
		if i < 0 {
			return ""
		}
		text, _ := syntax.StaticName(segments[i])
		return text
	}
	for i := range segments {
		if name(i) != "services" {
			continue
		}
		before := i - 1
		if before >= 0 && name(before) == "user" {
			before--
		}
		if before >= 0 && name(before) == "systemd" || before < 0 && insideSystemd(b.Parent(), i == 1) {
			return segments[i+1:], true
		}
	}
	if last := len(segments) - 1; name(last) == "systemd" && !literalSet(b.Expression()) {
		return nil, true
	}
	return nil, false
}

// insideSystemd reports whether a set with this binding is the value of `systemd`, or of
// `systemd.user` unless user is set, which says that the binding has that name itself.
func insideSystemd(n syntax.Node, user bool) bool {
	for range maxFollowed {
		if n.IsZero() {
			return false
		}
		if b, ok := syntax.AsBinding(n); ok {
			segments := b.AttrPath().NamedChildren()
			last := len(segments) - 1
			name, _ := syntax.StaticName(segments[last])
			if name == "user" && !user {
				if user = true; last > 0 {
					name, _ = syntax.StaticName(segments[last-1])
				} else {
					n = n.Parent()
					continue
				}
			}
			return name == "systemd"
		}
		if n.Kind() == "function_expression" {
			return false
		}
		n = n.Parent()
	}
	return false
}

func literalSet(n syntax.Node) bool {
	kind := syntax.Unwrap(n).Kind()
	return kind == "attrset_expression" || kind == "rec_attrset_expression"
}

// services reads the value at names below `systemd.services`.
func (r *reader) services(found *[]Setting, names []syntax.Node, value syntax.Node, depth int) {
	if len(names) > 0 {
		r.options(found, serviceNamed(names[0]), names[1:], value, depth)
		return
	}
	any := Setting{dynamic: true}
	r.each(value, depth, func(set syntax.Node, depth int) {
		for _, n := range set.Entries() {
			if b, ok := syntax.AsBinding(n); ok {
				r.services(found, b.AttrPath().NamedChildren(), b.Expression(), depth)
				continue
			}
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				*found = append(*found, serviceNamed(attr))
			}
		}
	}, func(n syntax.Node, depth int) {
		// `lib.genAttrs names (name: { })` and `lib.mapAttrs (name: value: { }) set`
		name, args := call(n)
		if (name == "genAttrs" || name == "mapAttrs") && len(args) == 2 {
			named := []Setting{any}
			if name == "genAttrs" {
				named = r.servicesNamed(args[0])
				slices.Reverse(args)
			}
			if f := syntax.Unwrap(args[0]); f.Kind() == "function_expression" {
				if name == "mapAttrs" {
					f = syntax.Unwrap(f.ChildByFieldName("body"))
				}
				if f.Kind() == "function_expression" {
					for _, s := range named {
						r.options(found, s, nil, f.ChildByFieldName("body"), depth)
					}
					return
				}
			}
			*found = append(*found, named...)
			return
		}
		*found = append(*found, any)
	})
}

// servicesNamed returns a setting for each service in a list of names.
func (r *reader) servicesNamed(names syntax.Node) (found []Setting) {
	_, ok := syntax.AsList(syntax.Unwrap(names))
	if !ok {
		return []Setting{{dynamic: true}}
	}
	for _, name := range syntax.Unwrap(names).NamedChildren() {
		if name.Kind() == "string_expression" {
			found = append(found, serviceNamed(name))
		} else {
			found = append(found, Setting{dynamic: true})
		}
	}
	return found
}

// serviceNamed returns a setting of the service that a name in a path stands for.
func serviceNamed(n syntax.Node) Setting {
	if name, ok := syntax.StaticName(n); ok {
		return Setting{prefix: name}
	}
	s := Setting{dynamic: true}
	if parts := n.NamedChildren(); n.Kind() == "string_expression" && len(parts) > 0 {
		if first := parts[0]; first.Kind() == "string_fragment" {
			s.prefix = first.Text()
		}
		if last := parts[len(parts)-1]; last.Kind() == "string_fragment" {
			s.suffix = last.Text()
		}
	}
	return s
}

// options reads the value at names below the service of s.
func (r *reader) options(found *[]Setting, s Setting, names []syntax.Node, value syntax.Node, depth int) {
	if len(names) > 0 {
		name, ok := syntax.StaticName(names[0])
		if ok && !relevant[name] {
			return
		}
		s.option = name
		switch {
		case !ok || name == "imports":
			*found = append(*found, s)
		case name == "environment":
			r.environment(found, s, names[1:], value, depth, "PATH")
		case name == "serviceConfig":
			r.environment(found, s, names[1:], value, depth, environmentOptions...)
		default:
			s.value = value
			*found = append(*found, s)
		}
		return
	}
	r.each(value, depth, func(set syntax.Node, depth int) {
		for _, n := range set.Entries() {
			if b, ok := syntax.AsBinding(n); ok {
				r.options(found, s, b.AttrPath().NamedChildren(), b.Expression(), depth)
				continue
			}
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				if name, ok := syntax.StaticName(attr); !ok || relevant[name] {
					s := s
					s.option = name
					*found = append(*found, s)
				}
			}
		}
	}, func(syntax.Node, int) { *found = append(*found, s) })
}

// environment notes whether one of keys is set.
func (r *reader) environment(found *[]Setting, s Setting, names []syntax.Node, value syntax.Node, depth int, keys ...string) {
	note := func(attr, value syntax.Node) {
		name, ok := syntax.StaticName(attr)
		if ok && !slices.Contains(keys, name) {
			return
		}
		s := s
		s.option, s.value = name, value
		*found = append(*found, s)
	}
	if len(names) > 0 {
		note(names[0], value)
		return
	}
	if r.replaced(value) { // so another module has the service too
		*found = append(*found, s)
	}
	r.each(value, depth, func(set syntax.Node, _ int) {
		for _, n := range set.Entries() {
			if b, ok := syntax.AsBinding(n); ok {
				note(b.AttrPath().NamedChildren()[0], b.Expression())
				continue
			}
			for _, attr := range n.ChildByFieldName("attrs").NamedChildren() {
				note(attr, syntax.Node{})
			}
		}
	}, func(syntax.Node, int) { *found = append(*found, s) })
}

// each calls set for every literal set that value consists of, and other for the parts that
// are something else.
func (r *reader) each(value syntax.Node, depth int, set, other func(n syntax.Node, depth int)) {
	n := syntax.Unwrap(value)
	if depth++; depth > maxFollowed || n.IsZero() {
		other(n, depth)
		return
	}
	next := func(n syntax.Node) { r.each(n, depth, set, other) }
	switch n.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		set(n, depth)
	case "with_expression", "let_expression", "assert_expression":
		next(n.ChildByFieldName("body"))
	case "if_expression":
		next(n.ChildByFieldName("consequence"))
		next(n.ChildByFieldName("alternative"))
	case "binary_expression":
		if n.ChildByFieldName("operator").Text() != "//" {
			other(n, depth)
			return
		}
		next(n.ChildByFieldName("left"))
		next(n.ChildByFieldName("right"))
	case "variable_expression":
		if value := r.value(n); !value.IsZero() {
			next(value)
		} else {
			other(n, depth)
		}
	case "apply_expression":
		name, args := call(n)
		switch {
		case (name == "mkIf" || name == "optionalAttrs" || name == "mkOverride") && len(args) == 2:
			next(args[1])
		case (name == "mkForce" || name == "mkDefault") && len(args) == 1:
			next(args[0])
		case name == "mkMerge" && len(args) == 1 && syntax.Unwrap(args[0]).Kind() == "list_expression":
			for _, element := range syntax.Unwrap(args[0]).NamedChildren() {
				next(element)
			}
		default:
			other(n, depth)
		}
	default:
		other(n, depth)
	}
}

// Question asks the other files of a workspace whether one of them can change what a script
// finds. It names the service, the file that the script is in, and the packages.
type Question string

const questionMark = "\x00"

func ask(l list, path string) Question {
	parts := []string{l.service, path}
	for _, e := range l.entries {
		if !slices.Contains(parts[2:], e.name) {
			parts = append(parts, e.name)
		}
	}
	return Question(questionMark + strings.Join(parts, questionMark))
}

// AsQuestion reports whether text is a Question.
func AsQuestion(text string) (Question, bool) {
	return Question(text), strings.HasPrefix(text, questionMark)
}

// Answers is what one file says to every Question.
type Answers struct {
	settings []Setting
	// defaults says that the file changes systemd.defaultPath, which is behind the path
	// of every service.
	defaults bool
	// replaced has the packages that an overlay in the file defines.
	replaced map[string]bool
	unread   bool
}

// Unread is the answer of a file that nixls cannot read.
var Unread = &Answers{unread: true}

// MayAnswer reports whether the text of a file has anything that can answer a Question.
func MayAnswer(content []byte) bool {
	return bytes.Contains(content, []byte("systemd")) || overlays(content)
}

func overlays(content []byte) bool {
	return bytes.Contains(content, []byte("prev")) || bytes.Contains(content, []byte("super")) ||
		bytes.Contains(content, []byte("verlay")) || bytes.Contains(content, []byte("packageOverrides"))
}

// AnswersOf reads a file.
func AnswersOf(tree *syntax.Tree, file *scopes.File) *Answers {
	a := &Answers{replaced: map[string]bool{}}
	r := &reader{tree: tree, file: file}
	if bytes.Contains(tree.Content(), []byte("systemd")) {
		for _, s := range r.settingsOf() {
			s.value = syntax.Node{} // it would keep the tree
			a.settings = append(a.settings, s)
		}
	}
	replaces := overlays(tree.Content())
	tree.Walk(func(n syntax.Node) bool {
		b, ok := syntax.AsBinding(n)
		if !ok {
			return true
		}
		segments := b.AttrPath().NamedChildren()
		name, _ := syntax.StaticName(segments[len(segments)-1])
		if name == "defaultPath" {
			if function, _ := call(b.Expression()); function != "mkOption" {
				a.defaults = true
			}
		}
		if replaces && inOverlay(n) {
			first, _ := syntax.StaticName(segments[0])
			a.replaced[first] = true
		}
		return true
	})
	return a
}

// inOverlay reports whether binding is in the set that an overlay returns, or in
// `packageOverrides`.
func inOverlay(binding syntax.Node) bool {
	n := binding.Parent()
	for range maxFollowed {
		parent := n.Parent()
		if _, ok := syntax.AsBinding(parent); ok || parent.IsZero() {
			return false
		}
		if parent.Kind() == "function_expression" {
			if outer := parent.Parent(); outer.Kind() == "function_expression" {
				return true
			} else if b, ok := syntax.AsBinding(outer); ok {
				names := b.AttrPath().NamedChildren()
				name, _ := syntax.StaticName(names[len(names)-1])
				return strings.Contains(name, "ackageOverrides") || strings.Contains(name, "verlay")
			}
			return false
		}
		n = parent
	}
	return false
}

// Affects reports whether the file at path can change the answer to q.
func (a *Answers) Affects(q Question, path string) bool {
	if a == nil {
		return false
	}
	parts := strings.Split(string(q), questionMark)
	if len(parts) < 3 {
		return true
	}
	service, asker, names := parts[1], parts[2], parts[3:]
	if a.unread && path != asker || a.defaults && service != "" {
		return true
	}
	if slices.ContainsFunc(names, func(name string) bool { return a.replaced[name] }) {
		return true
	}
	// Its own file was read when the question came up.
	return service != "" && path != asker && slices.ContainsFunc(a.settings, func(s Setting) bool {
		return s.option != "ExecStart" && s.matches(service) // ExecStart does not change what is on PATH
	})
}
