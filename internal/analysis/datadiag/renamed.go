package datadiag

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	// CodeRenamedOption marks an option that has a new path.
	CodeRenamedOption = "renamed-option"
	// CodeRemovedOption marks an option that no longer exists.
	CodeRemovedOption = "removed-option"
)

// RenamedOptions reports the options a module sets that its release of NixOS or
// Home Manager renamed or removed. The one suggestion of a finding, if any, is
// the attribute path to write instead. Unknown releases yield nothing, and so does
// an option of a path that several module systems have, unless the file shows which
// one it is for.
func RenamedOptions(tree *syntax.Tree, index *options.Index, at renamed.Releases) []Diagnostic {
	found, _ := renamedOptions(tree, index, at)
	return found
}

// RenamedOptionEdits returns the edits that rename every option in the file that
// has a safe new path, in source order.
func RenamedOptionEdits(tree *syntax.Tree, index *options.Index, at renamed.Releases) []syntax.Edit {
	found, targets := renamedOptions(tree, index, at)
	var edits []syntax.Edit
	var taken []string
	for _, d := range found {
		if len(d.Suggestions) == 0 {
			continue
		}
		// Two old names may have the same new one, and only one of them can take it.
		target := targets[d.Range] + "."
		if slices.ContainsFunc(taken, func(other string) bool {
			return strings.HasPrefix(target, other) || strings.HasPrefix(other, target)
		}) {
			continue
		}
		taken = append(taken, target)
		edits = append(edits, syntax.Edit{Range: d.Range, NewText: []byte(d.Suggestions[0])})
	}
	return edits
}

// renamedOptions also returns the full new path of every suggestion.
func renamedOptions(tree *syntax.Tree, index *options.Index, at renamed.Releases) ([]Diagnostic, map[syntax.Range]string) {
	if tree == nil || index == nil || at == (renamed.Releases{}) || tree.Root().HasError() {
		return nil, nil
	}
	var w settingWalk
	w.value(tree.Body(), place{}, 0)
	if w.disables {
		return nil, nil // the module that renamed the option may be off
	}

	var bindings []moduleBinding
	var hits []hit
	known, inHome, end := 0, false, 0
	for _, s := range w.settings {
		if !s.home {
			bindings = append(bindings, moduleBinding{segs: s.path, value: s.value})
			inHome = inHome || s.path[0] == "home"
			if _, ok := index.Type(s.path); ok {
				known++
			}
		} else {
			known = 2 // only a module sets home-manager.users
		}
		if s.start < end {
			continue // inside an option that is itself renamed
		}
		if h, ok := s.lookup(index, at); ok {
			hits, end = append(hits, h), s.end
			known++
		}
	}
	if len(hits) == 0 {
		return nil, nil
	}
	if _, config := moduleShape(tree); !config && known < 2 {
		return nil, nil
	}

	declared, inNixOS := declaredOptions(tree), showsNixOS(bindings, index)
	targets := map[syntax.Range]string{}
	var findings []diag.Finding
	for _, h := range hits {
		here, elsewhere := inNixOS, inHome
		if h.system == renamed.HomeManager {
			here, elsewhere = inHome, inNixOS
		}
		name := quotedPath(h.path[:h.n])
		if !h.home && (elsewhere || h.entry.Shared && !here) || declared[strings.Join(h.path[:h.n], ".")] {
			continue
		}
		code, message := CodeRenamedOption, "option "+name+" was "
		var fixes []string
		switch h.entry.Kind {
		case renamed.Renamed:
			message += "renamed to " + h.entry.Text
			if text, target, ok := h.rewrite(tree); ok {
				fixes = []string{text}
				targets[h.at] = target
			}
		case renamed.Changed:
			message += "replaced by " + h.entry.Text + ", which takes a different value"
		case renamed.Removed:
			code, message = CodeRemovedOption, message+"removed"
			if h.entry.Text != "" {
				message += ": " + h.entry.Text
			}
		}
		findings = append(findings, diag.New(h.at, syntax.SeverityWarning, code, message, fixes...))
	}
	return publish(tree, findings), targets
}

// place is where a set sits in a module.
type place struct {
	home   bool     // in a Home Manager module inside a NixOS one
	prefix []string // the option path of the set
	// root is the outermost literal set around this one that Nix merges with it,
	// and inner is the path from there.
	root  syntax.Node
	inner []string
}

// setting is one definition in a module.
type setting struct {
	place
	path       []string // the option path, up to the first computed name
	names      syntax.AttrPath
	first      int // the index in names where path goes on after prefix
	at         syntax.Range
	start, end int
	value      syntax.Node // zero for an inherited name
	fixed      bool        // the new path cannot be written here
}

// hit is a setting whose first n names are an option in the table.
type hit struct {
	setting
	n      int
	system renamed.System
	entry  renamed.Entry
}

// lookup finds the table's entry for the setting or for an option around it that
// its attribute path names.
func (s setting) lookup(index *options.Index, at renamed.Releases) (hit, bool) {
	for n := min(len(s.path), renamed.MaxNames); n > len(s.prefix); n-- {
		path := quotedPath(s.path[:n])
		if entry := renamed.Lookup(renamed.HomeManager, at.HomeManager, path); entry.Kind != 0 {
			return hit{s, n, renamed.HomeManager, entry}, true
		}
		if s.home {
			continue
		}
		if entry := renamed.Lookup(renamed.NixOS, at.NixOS, path); entry.Kind != 0 {
			_, documented := index.Type(s.path[:n]) // it came back since
			return hit{s, n, renamed.NixOS, entry}, !documented
		}
	}
	return hit{}, false
}

// rewrite returns the attribute path that sets the new option from the same
// place, and the full path it sets. It fails when the new option is outside the
// enclosing sets, or is defined there already.
func (h hit) rewrite(tree *syntax.Tree) (text, target string, ok bool) {
	parsed, err := syntax.Parse([]byte("{ " + h.entry.Text + " = 0; }"))
	if err != nil || h.fixed {
		return "", "", false
	}
	var full []string
	for _, entry := range parsed.Body().Entries() {
		full, _ = syntax.StaticPath(entry.ChildByFieldName("attrpath"))
	}
	if len(full) <= len(h.prefix) || !slices.Equal(full[:len(h.prefix)], h.prefix) {
		return "", "", false
	}
	added := full[len(h.prefix):]

	outer, ok := h.names[:h.first].Static()
	if !ok && h.first > 0 {
		return "", "", false
	}
	rest, ok := h.names[h.first:].Static()
	if !ok {
		return "", "", false
	}
	rest = rest[h.n-len(h.prefix):]
	attr, missing := attrset.Of(h.root).Lookup(slices.Concat(h.inner, outer, added, rest))
	if len(missing) == 0 || attr != nil && (attr.Set == nil || attr.Set.Incomplete || slices.ContainsFunc(attr.Defs, func(d attrset.Def) bool {
		return d.Value.Kind() == "rec_attrset_expression"
	})) {
		return "", "", false
	}

	src := tree.Content()
	from := tree.OffsetAt(h.names[h.first].Range().Start)
	to := tree.OffsetAt(h.names[h.first+h.n-len(h.prefix)-1].Range().End)
	text = string(src[tree.OffsetAt(h.at.Start):from]) + quotedPath(added) + string(src[to:tree.OffsetAt(h.at.End)])
	return text, quotedPath(slices.Concat(h.inner, outer, added, rest)), true
}

func quotedPath(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = syntax.QuoteAttr(name)
	}
	return strings.Join(quoted, ".")
}

// settingWalk collects the settings of a module, outer ones first. Unlike
// gatherModuleBindings it follows the functions that pass settings through, and
// Home Manager modules inside a NixOS one.
type settingWalk struct {
	settings []setting
	disables bool // the module has disabledModules
}

// passThrough maps functions that return their last argument, as far as options
// are concerned, to the number of arguments.
var passThrough = map[string]int{
	"mkIf": 2, "optionalAttrs": 2, "mkOverride": 2, "mkOrder": 2,
	"mkDefault": 1, "mkForce": 1, "mkBefore": 1, "mkAfter": 1, "mkMerge": 1,
}

func (w *settingWalk) value(n syntax.Node, p place, depth int) {
	if depth > maxUnwrap {
		return
	}
	n = syntax.Unwrap(n)
	switch n.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		w.set(n, p, depth)
		return
	case "function_expression":
		if len(p.prefix) == 0 {
			w.value(n.ChildByFieldName("body"), p, depth+1)
		}
		return
	}
	p.root, p.inner = syntax.Node{}, nil
	if n.Kind() == "binary_expression" && n.ChildByFieldName("operator").Text() == "//" {
		w.value(n.ChildByFieldName("left"), p, depth+1)
		w.value(n.ChildByFieldName("right"), p, depth+1)
		return
	}
	function, last, ok := syntax.Application(n)
	args := 1
	for ok {
		function = syntax.Unwrap(function)
		var next syntax.Node
		if next, _, ok = syntax.Application(function); ok {
			function = next
			args++
		}
	}
	name := function.Text()
	name = name[strings.LastIndexByte(name, '.')+1:]
	if args != passThrough[name] {
		return
	}
	if name != "mkMerge" {
		w.value(last, p, depth+1)
		return
	}
	w.list(last, p, depth+1)
}

func (w *settingWalk) list(n syntax.Node, p place, depth int) {
	if n = syntax.Unwrap(n); n.Kind() == "list_expression" {
		for _, item := range n.NamedChildren() {
			w.value(item, p, depth+1)
		}
	}
}

func (w *settingWalk) set(n syntax.Node, p place, depth int) {
	if p.root.IsZero() {
		p.root, p.inner = n, nil
	}
	fixed := n.Kind() == "rec_attrset_expression"
	for _, entry := range n.Entries() {
		if entry.Kind() != "binding" {
			for _, name := range syntax.AttrPathOf(entry.ChildByFieldName("attrs")) {
				s, ok := name.Static()
				if !ok || len(p.prefix) == 0 && firstSegmentSkip[s] {
					continue
				}
				w.settings = append(w.settings, setting{place: p, path: slices.Concat(p.prefix, []string{s}), at: name.Range(),
					start: entry.StartByte(), end: entry.EndByte(), fixed: true})
			}
			continue
		}
		w.binding(entry, p, fixed, depth)
	}
}

func (w *settingWalk) binding(entry syntax.Node, p place, fixed bool, depth int) {
	attrpath, value := entry.ChildByFieldName("attrpath"), entry.ChildByFieldName("expression")
	names := syntax.AttrPathOf(attrpath)
	static := make([]string, 0, len(names))
	for _, name := range names {
		s, ok := name.Static()
		if !ok {
			break
		}
		static = append(static, s)
	}
	inside := p // the place of value
	inside.inner = slices.Concat(p.inner, static)
	if len(static) < len(names) {
		inside.root, inside.inner = syntax.Node{}, nil
	}

	// Find where the option path starts: after a user of Home Manager and config.
	first := 0
	path := slices.Concat(p.prefix, static)
	if !p.home && len(path) >= 2 && path[0] == "home-manager" {
		if len(path) == 2 && len(static) == len(names) && path[1] == "sharedModules" {
			w.list(value, place{home: true}, depth+1)
			return
		}
		if user := 2 - len(p.prefix); path[1] == "users" && user < len(names) {
			p.home, p.prefix = true, nil
			first = user + 1
			path = static[min(first, len(static)):]
			if first > len(static) {
				path = nil // a computed user name
				for _, name := range names[first:] {
					s, ok := name.Static()
					if !ok {
						break
					}
					path = append(path, s)
				}
			}
		}
	}
	if len(p.prefix) == 0 && len(path) > 0 && path[0] == "config" {
		first++
		path = path[1:]
	}
	inside.home, inside.prefix = p.home, path
	if len(path) == 0 {
		if first == len(names) {
			w.value(value, inside, depth+1)
		}
		return
	}
	if len(p.prefix) == 0 && firstSegmentSkip[path[0]] {
		w.disables = w.disables || path[0] == "disabledModules"
		return
	}
	if len(path) > len(p.prefix) {
		w.settings = append(w.settings, setting{place: p, path: path, names: names, first: first, at: attrpath.Range(),
			start: entry.StartByte(), end: entry.EndByte(), value: value, fixed: fixed})
	}
	if len(path)-len(p.prefix) == len(names)-first {
		w.value(value, inside, depth+1)
	}
}
