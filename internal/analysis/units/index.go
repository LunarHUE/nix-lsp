package units

import (
	"maps"
	"slices"
	"strings"
)

// Index is what all files say about units. It is immutable.
type Index struct {
	files map[string]*File
	defs  map[string][]string // the files that define a unit, by its name with the kind
	refs  map[string][]string // the files that name a unit
	open  map[Open]bool
}

// NewIndex returns the index of files, by path. It keeps the map.
func NewIndex(files map[string]*File) *Index {
	x := &Index{files: files, defs: map[string][]string{}, refs: map[string][]string{}, open: map[Open]bool{}}
	add := func(to map[string][]string, unit, path string) {
		if paths := to[unit]; len(paths) == 0 || paths[len(paths)-1] != path {
			to[unit] = append(paths, path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		for i := range files[path].Defs {
			add(x.defs, files[path].Defs[i].Unit(), path)
		}
		for i := range files[path].Refs {
			add(x.refs, files[path].Refs[i].Text, path)
		}
		for _, o := range files[path].Open {
			x.open[o] = true
		}
	}
	return x
}

// File returns what is known about a file, which may be nil.
func (x *Index) File(path string) *File { return x.files[path] }

// Paths returns the files that say something about units, sorted.
func (x *Index) Paths() []string { return slices.Sorted(maps.Keys(x.files)) }

// Defining returns the files that may define the unit called text: the one with
// that name, or for an instance the template.
func (x *Index) Defining(text string) []string {
	paths := x.defs[text]
	if template := Template(text); template != "" {
		paths = slices.Concat(paths, x.defs[template])
		slices.Sort(paths)
		paths = slices.Compact(paths)
	}
	return paths
}

// Naming returns the files that name the unit called unit, or an instance if it is a
// template.
func (x *Index) Naming(unit string) []string {
	if !IsTemplate(unit) {
		return x.refs[unit]
	}
	var paths []string
	for text, more := range x.refs {
		if text == unit || Template(text) == unit {
			paths = append(paths, more...)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// Template returns the template that an instance such as backup@home.service is of:
// backup@.service. It returns "" for other units.
func Template(text string) string {
	name, kind, ok := Split(text)
	at := strings.IndexByte(name, '@')
	if !ok || at < 0 || at == len(name)-1 {
		return ""
	}
	return name[:at+1] + "." + kind
}

// IsTemplate reports whether unit is a template such as backup@.service.
func IsTemplate(unit string) bool { return strings.Contains(unit, "@.") }

// Names reports whether text names the unit called unit.
func Names(text, unit string) bool { return text == unit || IsTemplate(unit) && Template(text) == unit }

// Same reports whether other says the same as f but for the places in the source and the
// descriptions.
func (f *File) Same(other *File) bool {
	return other != nil && slices.Equal(f.Open, other.Open) &&
		slices.EqualFunc(f.Defs, other.Defs, func(a, b Def) bool {
			return a.Name == b.Name && a.Kind == b.Kind && a.Manager == b.Manager && a.Certain == b.Certain && a.Place == b.Place
		}) &&
		slices.EqualFunc(f.Refs, other.Refs, func(a, b Ref) bool { return a.Text == b.Text })
}
