package units

import (
	"bytes"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
)

// typo.go finds strings that name no unit, but nearly one of the workspace. Units also
// come from nixpkgs, packages and generators, so a name that nobody defines is mostly
// right. Only a typing mistake shows that it is not.

// Typo is a string that names a unit wrongly.
type Typo struct {
	Ref   *Ref
	Right string // the name that is meant
}

// shortest is the shortest name of a unit, without the kind, that can have a mistake.
const shortest = 6

// Typos returns the misspelled names in f, which is the file at path with content.
// others is the index of the workspace, and sameFlake says which files can be parts of
// the same configuration. Without an index it finds nothing, and ask says that one could
// tell more.
func (f *File) Typos(path string, content []byte, others *Index, sameFlake func(path string) bool) (found []Typo, ask bool) {
	var own map[string]bool
	for i := range f.Refs {
		r := &f.Refs[i]
		name, kind, ok := Split(r.Text)
		if !ok || r.Option == "" || !r.Certain || !r.Plain || len(name) < shortest ||
			strings.ContainsAny(name, `@%\`) || kind == "mount" || kind == "automount" || Known(r.Text) {
			continue
		}
		if own == nil {
			own = map[string]bool{}
			for i := range f.Defs {
				own[f.Defs[i].Unit()] = true
			}
		}
		if own[r.Text] {
			continue
		}
		if ask = true; others == nil {
			return nil, true
		}
		if right := f.meant(r, name, kind, path, content, others, sameFlake); right != "" {
			found = append(found, Typo{Ref: r, Right: right})
		}
	}
	return found, ask
}

// meant returns the unit that r means, or "" if r may be right.
func (f *File) meant(r *Ref, name, kind, path string, content []byte, others *Index, sameFlake func(path string) bool) string {
	if others.definedElsewhere(r.Text, path) || others.namedElsewhere(r.Text, path) {
		return ""
	}
	matches := func(o Open) bool { return o.Matches(name, kind) }
	if slices.ContainsFunc(f.Open, matches) {
		return ""
	}
	for o := range others.open {
		if matches(o) {
			return ""
		}
	}
	here := 0
	for i := range f.Refs {
		if f.Refs[i].Text == r.Text {
			if f.Refs[i].Owner != r.Owner {
				return "" // two units hardly have the same mistake
			}
			here++
		}
	}
	right, certain := "", false
	consider := func(defs []Def) bool {
		for i := range defs {
			d := &defs[i]
			if d.Kind != kind || d.Name == right && certain || !editdist.OneMistake(name, d.Name) {
				continue
			}
			if right != "" && right != d.Name {
				return false
			}
			right = d.Name
			certain = certain || d.Certain && d.Manager == r.Manager && d.Place == r.Place
		}
		return true
	}
	if !consider(f.Defs) {
		return ""
	}
	for unit, paths := range others.defs {
		other, ok := strings.CutSuffix(unit, "."+kind)
		if !ok || !editdist.OneMistake(name, other) {
			continue
		}
		if right != "" && right != other {
			return ""
		}
		right = other
		for _, at := range paths {
			if at != path && sameFlake(at) && !consider(others.files[at].Defs) {
				return ""
			}
		}
	}
	if !certain || !mistyped(name, right) || countWord(content, name) > here {
		return ""
	}
	return right + "." + kind
}

func (x *Index) definedElsewhere(unit, path string) bool {
	return slices.ContainsFunc(x.defs[unit], func(at string) bool { return at != path })
}

func (x *Index) namedElsewhere(unit, path string) bool {
	return slices.ContainsFunc(x.refs[unit], func(at string) bool { return at != path })
}

// mistyped reports whether a is more likely b with a typing mistake than another name,
// if they differ in one place. Numbers, and letters at the start or end of a word, often
// make another name: web1 and web2, mount and umount, resolve and resolved.
func mistyped(a, b string) bool {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	j := 0
	for j < len(a)-i && j < len(b)-i && a[len(a)-1-j] == b[len(b)-1-j] {
		j++
	}
	wordA, atA := word(a, i, len(a)-j)
	wordB, atB := word(b, i, len(b)-j)
	if wordA == "" || wordB == "" || atA || atB {
		return false
	}
	least := min(len(wordA), len(wordB))
	if len(a) == len(b) && i+j == len(a)-1 {
		return least >= 7 // one letter for another turns a short word into another word
	}
	return least >= 5
}

// word returns the word of name around name[from:to]. edge says that this part is at the
// start or end of the word. A word with a digit near the part, or a part with more than
// letters, gives "".
func word(name string, from, to int) (w string, edge bool) {
	for _, c := range []byte(name[max(from-1, 0):min(to+1, len(name))]) {
		if '0' <= c && c <= '9' {
			return "", false
		}
	}
	for _, c := range []byte(name[from:to]) {
		if !letter(c) {
			return "", false
		}
	}
	start, end := from, to
	for start > 0 && letter(name[start-1]) {
		start--
	}
	for end < len(name) && letter(name[end]) {
		end++
	}
	return name[start:end], start == from || end == to
}

func letter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// countWord returns how often name is in content and not a part of a longer name.
func countWord(content []byte, name string) int {
	count := 0
	part := func(at int) bool {
		return at >= 0 && at < len(content) && content[at] != '.' && content[at] != '\\' && content[at] != ':' && content[at] != '%' && nameByte(content[at])
	}
	for at := 0; ; {
		i := bytes.Index(content[at:], []byte(name))
		if i < 0 {
			return count
		}
		if at += i; !part(at-1) && !part(at+len(name)) {
			count++
		}
		at += len(name)
	}
}
