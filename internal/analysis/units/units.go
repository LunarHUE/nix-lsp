// Package units finds the systemd units that a Nix file defines and the strings that
// name one, such as "nginx.service". What it cannot read for certain it reports as
// open, so that nobody takes a unit for missing that may well be there.
package units

import (
	"bytes"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Manager is the systemd instance that has a unit. Each has its own units.
type Manager uint8

const (
	System Manager = iota
	User
	Initrd
)

func (m Manager) String() string { return [...]string{"system", "user", "initrd"}[m] }

// Def is a place that defines a unit, or a part of one.
type Def struct {
	Name    string // without the kind
	Kind    string // service, timer and so on
	Manager Manager
	Range   syntax.Range // of the name
	// Description is what the unit says about itself in a plain string, or "".
	Description string
	// Certain says that this is a unit of a NixOS configuration, and Place which of those
	// in the file, by the path before `systemd`. Other module systems have the same names.
	Certain bool
	Place   string
	// Again says that the same set defines the unit in an earlier line too.
	Again bool

	owner int // see Ref
	set   int // the start of the set or call that has the name
}

// Unit returns the name that other units use, such as nginx.service.
func (d *Def) Unit() string { return d.Name + "." + d.Kind }

// Has reports whether r, which is in the same file, is a part of the unit.
func (d *Def) Has(r *Ref) bool { return r.Option != "" && d.owner == r.Owner }

// Ref is a string that names a unit, or one where such a name belongs.
type Ref struct {
	Text  string
	Range syntax.Range // without the quotes
	// Option is the option or setting that takes the unit, such as after or Slice. It is
	// "" for a string elsewhere, which only looks like the name of a unit.
	Option  string
	Manager Manager
	Certain bool // see Def
	Place   string
	// Owner tells the units of the file that name others apart.
	Owner int
	// Plain says that the source has the text as it is, without escapes.
	Plain bool
}

// Open stands for units with a computed name. They are of any kind if Kind is "".
type Open struct {
	Kind           string
	Manager        Manager
	Prefix, Suffix string
}

// Matches reports whether the unit can be one of o.
func (o Open) Matches(name, kind string) bool {
	return (o.Kind == "" || o.Kind == kind) && len(name) >= len(o.Prefix)+len(o.Suffix) &&
		strings.HasPrefix(name, o.Prefix) && strings.HasSuffix(name, o.Suffix)
}

// File is what one file says about units, in source order. It is immutable.
type File struct {
	Defs []Def
	Refs []Ref
	Open []Open
}

// Kinds are the kinds of units that modules define.
var Kinds = []string{"service", "socket", "timer", "target", "path", "mount", "automount", "slice"}

// Split takes the name of a unit apart. It reports false for any other text.
func Split(text string) (name, kind string, ok bool) {
	i := strings.LastIndexByte(text, '.')
	if i <= 0 || !slices.Contains(Kinds, text[i+1:]) {
		return "", "", false
	}
	for _, c := range []byte(text[:i]) {
		if !nameByte(c) {
			return "", "", false
		}
	}
	return text[:i], text[i+1:], true
}

func nameByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte(":-_.\\@%", c) >= 0
}

// groups maps the options under `systemd` that hold units by name to their kind.
var groups = map[string]string{
	"services": "service", "sockets": "socket", "timers": "timer", "targets": "target", "paths": "path", "slices": "slice",
}

// lists maps the options that hold a list of units, which are named by `where`.
var lists = map[string]string{"mounts": "mount", "automounts": "automount"}

// Options are the options of a unit that take a list of other units.
var Options = []string{
	"after", "before", "wants", "requires", "requisite", "bindsTo", "partOf", "conflicts", "onFailure", "onSuccess",
	"upholds", "wantedBy", "requiredBy", "upheldBy",
}

// inUnit has the settings of the section [Unit] that take units.
var inUnit = []string{
	"After", "Before", "Wants", "Requires", "Requisite", "BindsTo", "PartOf", "Conflicts", "OnFailure", "OnSuccess",
	"Upholds", "JoinsNamespaceOf", "PropagatesReloadTo", "ReloadPropagatedFrom", "PropagatesStopTo", "StopPropagatedFrom",
}

// settings has the settings that take units by the option for their section. Home Manager
// uses the names of the sections.
var settings = map[string][]string{
	"unitConfig": inUnit, "Unit": inUnit, "Install": {"WantedBy", "RequiredBy", "UpheldBy", "Also"},
	"serviceConfig": {"Slice", "Sockets"}, "Service": {"Slice", "Sockets"},
	"timerConfig": {"Unit"}, "Timer": {"Unit"}, "pathConfig": {"Unit"}, "Path": {"Unit"},
	"socketConfig": {"Service", "Slice"}, "Socket": {"Service", "Slice"},
	"mountConfig": {"Slice"}, "Mount": {"Slice"},
}

// MayHave is a cheap test that leaves out most files without units.
func MayHave(content []byte) bool {
	return bytes.Contains(content, []byte("systemd")) || slices.ContainsFunc(Kinds, func(kind string) bool {
		return bytes.Contains(content, []byte("."+kind+`"`))
	})
}

// Place reads the path before `systemd` in an option path. It reports whether that is
// certainly a NixOS configuration, and which one.
func Place(owner []string) (place string, certain bool) {
	owner = slices.Clone(owner)
	if endsWith(owner, "boot", "initrd") {
		owner = owner[:len(owner)-2]
	}
	certain = len(owner) == 0 || len(owner) == 2 && owner[0] == "nodes"
	if endsWith(owner, "config") || endsWith(owner, "configuration") {
		owner, certain = owner[:len(owner)-1], true
	}
	return strings.Join(owner, "."), certain
}

func endsWith(path []string, suffix ...string) bool {
	return len(path) >= len(suffix) && slices.Equal(path[len(path)-len(suffix):], suffix)
}

// Extract reads a file. file is the scope analysis of the same tree.
func Extract(tree *syntax.Tree, file *scopes.File) *File {
	if tree == nil || file == nil {
		return &File{}
	}
	w := newWalker(tree, file)
	if !MayHave(w.content) {
		return w.out
	}
	w.run()
	return w.out
}

// at says where in the options of systemd a value belongs.
type at struct {
	level   level
	manager Manager
	certain bool
	place   string
	kind    string // of the units, below systemd
	set     int    // see Def
	owner   int    // of the unit, see Ref
	option  string // the section at the level inSection, and the setting for a string
	// argument says that the value of systemd is an argument of a function, which is mostly
	// the package.
	argument bool
	hm       bool // the unit is written the way Home Manager has it
}

type level uint8

const (
	inSystemd level = iota // below `systemd`
	inGroup                // below `systemd.services` and the like
	inList                 // `systemd.mounts` and the like
	aUnit                  // a unit
	inSection              // below serviceConfig and the like
)

type visit struct {
	start, end int
	level      level
	manager    Manager
	kind       string
	option     string
}

type note struct {
	description string
	startAt     bool
	also        []int // the owners before that share a value with this one
}

type walker struct {
	tree    *syntax.Tree
	content []byte // of tree, which copies it for each caller
	file    *scopes.File
	out     *File
	// seen has the owner that a value was first looked at for. Many units can share one.
	seen map[visit]int
	// named has the start of every string that is in out.Refs.
	named map[int]bool
	// notes has what the units say about themselves, by owner.
	notes map[int]*note
	steps int // for the growth test
}

func newWalker(tree *syntax.Tree, file *scopes.File) *walker {
	return &walker{tree: tree, content: tree.Content(), file: file, out: &File{}, seen: map[visit]int{}, named: map[int]bool{}, notes: map[int]*note{}}
}

func (w *walker) run() {
	var found, others []syntax.Node
	content := w.content
	w.tree.Walk(func(n syntax.Node) bool {
		w.steps++
		// Nearly every node fails these cheap tests.
		text := content[n.StartByte():n.EndByte()]
		if string(text) == "systemd" {
			if set := scopes.SetOfName(n); !set.IsZero() {
				found = append(found, set)
			}
		} else if len(text) > 0 && text[len(text)-1] == '"' && n.Kind() == "string_expression" {
			if i := bytes.LastIndexByte(text, '.'); i > 1 && slices.Contains(Kinds, string(text[i+1:len(text)-1])) {
				others = append(others, n)
			}
		}
		return true
	})
	// The outer sets go first, and each only once.
	slices.SortFunc(found, func(a, b syntax.Node) int { return a.StartByte() - b.StartByte() })
	for i, set := range found {
		if i == 0 || set != found[i-1] {
			w.enter(set)
		}
	}
	for _, n := range others {
		if w.named[n.StartByte()] || n.Parent().Kind() == "attrpath" {
			continue
		}
		if text, ok := syntax.StaticName(n); ok {
			if _, _, ok := Split(text); ok {
				w.out.Refs = append(w.out.Refs, Ref{Text: strings.Clone(text), Range: inside(w.tree, n), Owner: -1})
			}
		}
	}
	w.describe()
	slices.SortStableFunc(w.out.Refs, func(a, b Ref) int { return comparePositions(a.Range.Start, b.Range.Start) })
	slices.SortStableFunc(w.out.Defs, func(a, b Def) int { return comparePositions(a.Range.Start, b.Range.Start) })
	w.out.Defs, w.out.Refs, w.out.Open = slices.Clip(w.out.Defs), slices.Clip(w.out.Refs), slices.Clip(w.out.Open)
}

func comparePositions(a, b syntax.Position) int {
	if a.Line != b.Line {
		return a.Line - b.Line
	}
	return a.Character - b.Character
}

// inside returns the range of what is between the quotes.
func inside(tree *syntax.Tree, n syntax.Node) syntax.Range {
	return syntax.Range{Start: tree.PositionAt(n.StartByte() + 1), End: tree.PositionAt(n.EndByte() - 1)}
}

// enter follows the bindings of set that have `systemd` in their name.
func (w *walker) enter(set syntax.Node) {
	var owner []string
	climbed, known, argument := false, false, false
	for _, entry := range set.Entries() {
		w.steps++
		names := syntax.AttrPathOf(entry.ChildByFieldName("attrpath"))
		var before []string
		for i, name := range names {
			text, ok := name.Static()
			if !ok {
				break
			}
			if text != "systemd" {
				before = append(before, text)
				continue
			}
			if !climbed {
				var stop syntax.Node
				owner, stop = scopes.AssignedPath(set, &w.steps)
				climbed, known, argument = true, !stop.IsZero(), stop.Kind() == "apply_expression"
			}
			path := slices.Concat(owner, before)
			if slices.Contains(path, "options") {
				break
			}
			to := at{level: inSystemd, place: "?", set: set.StartByte(), argument: argument && len(path) == 0}
			if endsWith(path, "boot", "initrd") {
				to.manager = Initrd
			}
			if known {
				to.place, to.certain = Place(path)
			}
			w.path(names[i+1:], entry.ChildByFieldName("expression"), to)
			break
		}
	}
}

// path goes along the rest of an attribute path and then into its value.
func (w *walker) path(names syntax.AttrPath, value syntax.Node, to at) {
	for i, name := range names {
		text, ok := name.Static()
		if to.level == inGroup && !ok {
			w.computed(name, to)
		}
		if !ok && to.level != inGroup {
			return
		}
		if to, ok = w.step(text, ok, name.Range(), value, i == len(names)-1, to); !ok {
			return
		}
	}
	w.value(value, to)
}

// step goes below one name. value is that of the whole path, and of the name if last is
// set. It reports false where there is nothing to find.
func (w *walker) step(name string, static bool, r syntax.Range, value syntax.Node, last bool, to at) (at, bool) {
	switch to.level {
	case inSystemd:
		switch {
		case name == "user":
			to.manager = User
			return to, true
		case name == "units":
			to.level, to.kind = inGroup, ""
		case groups[name] != "":
			to.level, to.kind = inGroup, groups[name]
		case lists[name] != "":
			to.level, to.kind = inList, lists[name]
		default:
			return to, false
		}
		return to, true
	case inGroup:
		to.owner = w.tree.OffsetAt(r.Start)
		if static {
			w.define(name, r, to)
		}
		to.level = aUnit
		return to, true
	case aUnit:
		if _, ok := settings[name]; ok {
			to.level, to.option = inSection, name
			to.hm = to.hm || name[0] < 'a'
			return to, true
		}
		if !last {
			return to, false
		}
		switch {
		case slices.Contains(Options, name):
			to.option = name
			w.units(value, to)
		case name == "aliases":
			to.option = name
			w.strings(value, to, func(n syntax.Node, text string) {
				if name, kind, ok := Split(text); ok {
					to.kind = kind
					w.define(name, inside(w.tree, n), to)
				}
			})
		case name == "description":
			w.description(value, to)
		case name == "startAt":
			w.note(to.owner).startAt = true
		}
	case inSection:
		if last && name == "Description" && (to.option == "Unit" || to.option == "unitConfig") {
			w.description(value, to)
		}
		if last && slices.Contains(settings[to.option], name) {
			to.option = name
			to.certain = to.certain && !to.hm
			w.units(value, to)
		}
	}
	return to, false
}

// define adds the unit called name, or what name says below `systemd.units`.
func (w *walker) define(name string, r syntax.Range, to at) {
	kind := to.kind
	if kind == "" {
		var ok bool
		if name, kind, ok = Split(name); !ok {
			return
		}
	}
	if name == "" {
		return
	}
	w.out.Defs = append(w.out.Defs, Def{Name: strings.Clone(name), Kind: kind, Manager: to.manager, Range: r, Certain: to.certain, Place: to.place, owner: to.owner, set: to.set})
}

func (w *walker) open(kind, prefix, suffix string, to at) {
	o := Open{Kind: kind, Manager: to.manager, Prefix: strings.Clone(prefix), Suffix: strings.Clone(suffix)}
	if len(w.out.Open) > 50 || !slices.Contains(w.out.Open, o) { // do not search a long list
		w.out.Open = append(w.out.Open, o)
	}
}

// computed adds the units that a name with `${ }` can stand for.
func (w *walker) computed(name syntax.AttrName, to at) {
	r := name.Range()
	prefix, suffix := around(string(w.content[w.tree.OffsetAt(r.Start):w.tree.OffsetAt(r.End)]))
	if to.kind == "" {
		for _, kind := range Kinds {
			if rest, ok := strings.CutSuffix(suffix, "."+kind); ok {
				w.open(kind, prefix, rest, to)
				return
			}
		}
		suffix = ""
	}
	w.open(to.kind, prefix, suffix, to)
}

// around returns the plain text before the first `${` of a name or string and after the
// last one. Any doubt makes them shorter.
func around(source string) (prefix, suffix string) {
	source, quoted := strings.CutPrefix(source, `"`)
	if !quoted || !strings.HasSuffix(source, `"`) {
		return "", ""
	}
	source = source[:len(source)-1]
	first, last := strings.Index(source, "${"), strings.LastIndexByte(source, '}')
	if first < 0 || last < first || strings.ContainsAny(source[:first]+source[last+1:], "\\$\n\"") {
		return "", ""
	}
	return source[:first], source[last+1:]
}

// value looks at what value can be at the place that to says.
func (w *walker) value(value syntax.Node, to at) {
	w.follow(value, to, func(n syntax.Node) {
		if entries := n.Entries(); entries != nil || strings.HasSuffix(n.Kind(), "attrset_expression") {
			w.set(entries, to)
			return
		}
		if to.level != inSystemd && to.level != inGroup && to.level != inList || to.level == inSystemd && (!to.certain || to.argument) {
			return
		}
		if to.level != inGroup || !w.generated(n, to) {
			w.open(to.kind, "", "", to)
		}
	})
}

// set looks at the entries of an attribute set.
func (w *walker) set(entries []syntax.Node, to at) {
	if len(entries) > 0 {
		to.set = entries[0].StartByte()
	}
	if to.level == inList {
		to.owner = to.set
		w.mount(entries, to)
		to.level = aUnit
	}
	for _, entry := range entries {
		w.steps++
		if names := syntax.AttrPathOf(entry.ChildByFieldName("attrpath")); names != nil {
			w.path(names, entry.ChildByFieldName("expression"), to)
			continue
		}
		if to.level != inGroup {
			continue
		}
		for _, name := range syntax.AttrPathOf(entry.ChildByFieldName("attrs")) {
			if text, ok := name.Static(); ok {
				to.owner = w.tree.OffsetAt(name.Range().Start)
				w.define(text, name.Range(), to)
			}
		}
	}
}

func (w *walker) note(owner int) *note {
	if w.notes[owner] == nil {
		w.notes[owner] = &note{}
	}
	return w.notes[owner]
}

func (w *walker) description(value syntax.Node, to at) {
	to.option = "description"
	w.strings(value, to, func(_ syntax.Node, text string) {
		if n := w.note(to.owner); n.description == "" {
			n.description = strings.Clone(text)
		}
	})
}

// describe adds to the definitions what the units say about themselves.
func (w *walker) describe() {
	type key struct {
		unit    string
		manager Manager
		set     int
	}
	first := map[key]int{}
	for i := range w.out.Defs {
		d := &w.out.Defs[i]
		description, startAt := w.told(d.owner, 0)
		d.Description = description
		if startAt && d.Kind == "service" {
			timer := *d
			timer.Kind, timer.Description = "timer", ""
			w.out.Defs = append(w.out.Defs, timer)
			d = &w.out.Defs[i]
		}
		if at, ok := first[key{d.Unit(), d.Manager, d.set}]; !ok {
			first[key{d.Unit(), d.Manager, d.set}] = i
		} else if d.Again = true; w.out.Defs[at].Description == "" {
			w.out.Defs[at].Description = d.Description
		}
	}
}

// told returns what a unit says about itself, maybe in a value that it shares.
func (w *walker) told(owner, depth int) (description string, startAt bool) {
	n := w.notes[owner]
	if n == nil || depth > maxShared {
		return "", false
	}
	description, startAt = n.description, n.startAt
	for i, other := range n.also {
		if i == maxShared {
			break
		}
		more, timer := w.told(other, depth+1)
		if description == "" {
			description = more
		}
		startAt = startAt || timer
	}
	return description, startAt
}

// maxShared bounds how many shared values of a unit count for its description.
const maxShared = 4

// mount defines the unit for an element of systemd.mounts.
func (w *walker) mount(entries []syntax.Node, to at) {
	for _, entry := range entries {
		names, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
		if !ok || !slices.Equal(names, []string{"where"}) {
			continue
		}
		value := entry.ChildByFieldName("expression")
		if text, ok := syntax.StaticName(value); ok && value.Kind() == "string_expression" {
			w.define(Escape(text), inside(w.tree, value), to)
			return
		}
	}
	w.open(to.kind, "", "", to)
}

// Escape returns the name of the unit for a path, as systemd-escape --path does.
func Escape(path string) string {
	path = strings.Trim(path, "/")
	if path == "" {
		return "-"
	}
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '/':
			if path[i-1] != '/' {
				b.WriteByte('-')
			}
		case c == '.' && i == 0, !nameByte(c), strings.IndexByte("-\\@%", c) >= 0:
			const hex = "0123456789abcdef"
			b.WriteString(`\x` + string(hex[c>>4]) + string(hex[c&15]))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// wrappers are the functions of lib whose result has the content of their last argument,
// with the number of arguments before it. scopes.ModuleWrapper knows more.
var wrappers = map[string]int{
	"optional": 1, "optionals": 1, "optionalAttrs": 1, "filterAttrs": 1, "toList": 0, "unique": 0, "flatten": 0,
	"concatLists": 0, "mkMerge": 0, "filter": 1, "sort": 1,
}

// follow calls f for every expression that is a part of value: the branches of an if,
// both sides of `//` and `++`, the elements of lists, the values of variables and so on.
func (w *walker) follow(value syntax.Node, to at, f func(syntax.Node)) {
	w.steps++
	n := syntax.Unwrap(value)
	if n.IsZero() {
		return
	}
	switch n.Kind() {
	case "if_expression":
		w.follow(n.ChildByFieldName("consequence"), to, f)
		w.follow(n.ChildByFieldName("alternative"), to, f)
		return
	case "list_expression":
		for _, element := range n.NamedChildren() {
			w.follow(element, to, f)
		}
		return
	case "binary_expression":
		if op := n.ChildByFieldName("operator").Text(); op == "//" || op == "++" {
			w.follow(n.ChildByFieldName("left"), to, f)
			w.follow(n.ChildByFieldName("right"), to, f)
			return
		}
	case "variable_expression":
		if value := w.variable(n); !value.IsZero() {
			w.once(value, to, f)
			return
		}
	}
	if function, args := scopes.Call(n); len(args) > 0 {
		name := scopes.CalledName(function)
		before, ok := scopes.ModuleWrapper(name)
		if !ok {
			before, ok = wrappers[name]
		}
		if ok && len(args) == before+1 {
			w.follow(args[before], to, f)
			return
		}
		if name == "recursiveUpdate" && len(args) == 2 {
			w.follow(args[0], to, f)
			w.follow(args[1], to, f)
			return
		}
		if function.Kind() == "variable_expression" {
			if body := w.body(function, len(args)); !body.IsZero() {
				w.once(body, to, f)
				return
			}
		}
	}
	f(n)
}

// once is follow for a value that several places can share.
func (w *walker) once(value syntax.Node, to at, f func(syntax.Node)) {
	v := visit{value.StartByte(), value.EndByte(), to.level, to.manager, to.kind, to.option}
	if first, ok := w.seen[v]; ok {
		if n := w.note(to.owner); first != to.owner && len(n.also) < maxShared {
			n.also = append(n.also, first)
		}
		return
	}
	w.seen[v] = to.owner
	w.follow(value, to, f)
}

// variable returns the value of a variable of this file that has a single definition.
func (w *walker) variable(n syntax.Node) syntax.Node {
	r := w.file.ReferenceAt(n.Range().Start)
	if r == nil || r.Target == nil || r.Target.Dotted || r.Target.Var == nil || len(r.Target.Var.Defs) != 1 ||
		r.Target.Kind != scopes.LetBinding && r.Target.Kind != scopes.RecAttr {
		return syntax.Node{}
	}
	return r.Target.Value
}

// body returns the body of a function of this file, which takes args arguments.
func (w *walker) body(function syntax.Node, args int) syntax.Node {
	n := syntax.Unwrap(function)
	if n.Kind() == "variable_expression" {
		n = syntax.Unwrap(w.variable(n))
	}
	for range args {
		if n.Kind() != "function_expression" {
			return syntax.Node{}
		}
		n = syntax.Unwrap(n.ChildByFieldName("body"))
	}
	return n
}

// generated reads a call that makes a set of units. It reports false if it cannot tell
// their names.
func (w *walker) generated(n syntax.Node, to at) bool {
	function, args := scopes.Call(n)
	to.set, to.owner = n.StartByte(), n.StartByte()
	unit := to
	unit.level = aUnit
	switch name := scopes.CalledName(function); {
	case name == "genAttrs" && len(args) == 2:
		w.names(args[0], to)
		w.unit(w.body(args[1], 1), unit)
	case name == "mapAttrs" && len(args) == 2:
		w.follow(args[1], at{level: inGroup, option: "mapAttrs"}, func(n syntax.Node) {
			entries := n.Entries()
			if entries == nil && !strings.HasSuffix(n.Kind(), "attrset_expression") {
				w.open(to.kind, "", "", to)
			}
			for _, entry := range entries {
				names := syntax.AttrPathOf(entry.ChildByFieldName("attrpath"))
				if names == nil {
					names = syntax.AttrPathOf(entry.ChildByFieldName("attrs"))
				} else {
					names = names[:1]
				}
				for _, name := range names {
					if text, ok := name.Static(); ok {
						w.define(text, name.Range(), to)
					} else {
						w.computed(name, to)
					}
				}
			}
		})
		w.unit(w.body(args[0], 2), unit)
	case name == "mapAttrs'" && len(args) == 2:
		w.pair(w.body(args[0], 2), to)
	case name == "listToAttrs" && len(args) == 1:
		w.follow(args[0], at{level: inGroup, option: name}, func(n syntax.Node) {
			if function, args := scopes.Call(n); len(args) == 2 && scopes.CalledName(function) == "map" {
				w.pair(w.body(args[0], 1), to)
				return
			}
			w.pair(n, to)
		})
	default:
		return false
	}
	return true
}

func (w *walker) unit(value syntax.Node, to at) {
	if !value.IsZero() {
		w.value(value, to)
	}
}

// pair reads `nameValuePair name value` or `{ name = ...; value = ...; }`.
func (w *walker) pair(n syntax.Node, to at) {
	unit := to
	unit.level = aUnit
	if function, args := scopes.Call(n); len(args) == 2 && scopes.CalledName(function) == "nameValuePair" {
		w.names(args[0], to)
		w.unit(args[1], unit)
		return
	}
	named := false
	for _, entry := range n.Entries() {
		switch entry.ChildByFieldName("attrpath").Text() {
		case "name":
			named = true
			w.names(entry.ChildByFieldName("expression"), to)
		case "value":
			w.unit(entry.ChildByFieldName("expression"), unit)
		}
	}
	if !named {
		w.open(to.kind, "", "", to)
	}
}

// names defines a unit for each string that value can be.
func (w *walker) names(value syntax.Node, to at) {
	to.option = "names"
	w.follow(value, to, func(n syntax.Node) {
		if function, args := scopes.Call(n); len(args) == 2 && scopes.CalledName(function) == "map" {
			if body := w.body(args[0], 1); body.Kind() == "string_expression" {
				n = body
			}
		}
		if n.Kind() != "string_expression" {
			w.open(to.kind, "", "", to)
		} else if text, ok := syntax.StaticName(n); ok {
			w.define(text, inside(w.tree, n), to)
		} else {
			w.computed(syntax.AttrPathOf(n)[0], to)
		}
	})
}

// strings calls f for each plain string that value can be.
func (w *walker) strings(value syntax.Node, to at, f func(n syntax.Node, text string)) {
	w.follow(value, to, func(n syntax.Node) {
		if n.Kind() == "string_expression" {
			if text, ok := syntax.StaticName(n); ok {
				f(n, text)
			}
		}
	})
}

// units adds the strings in the value of an option that takes units.
func (w *walker) units(value syntax.Node, to at) {
	w.strings(value, to, func(n syntax.Node, text string) {
		if w.named[n.StartByte()] {
			return
		}
		w.named[n.StartByte()] = true
		ref := Ref{Option: to.option, Manager: to.manager, Certain: to.certain, Place: to.place, Owner: to.owner}
		start, end := n.StartByte()+1, n.EndByte()-1
		if ref.Plain = string(w.content[start:end]) == text; !ref.Plain || strings.TrimSpace(text) == "" {
			ref.Text, ref.Range = strings.Clone(text), inside(w.tree, n)
			w.out.Refs = append(w.out.Refs, ref)
			return
		}
		// systemd takes several units in one string.
		for from := 0; from < len(text); {
			length := strings.IndexAny(text[from:], " \t\n")
			if length < 0 {
				length = len(text) - from
			}
			if length > 0 {
				ref.Text = strings.Clone(text[from : from+length])
				ref.Range = syntax.Range{Start: w.tree.PositionAt(start + from), End: w.tree.PositionAt(start + from + length)}
				w.out.Refs = append(w.out.Refs, ref)
			}
			from += length + 1
		}
	})
}
