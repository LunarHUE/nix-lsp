package packages

import (
	_ "embed"
	"strings"
)

// names lists every top-level nixpkgs name in several releases, one per line.
// packages.json leaves out what is not a derivation on the build platform:
// aliases, functions, package sets, unfree and broken packages.
//
//go:embed names.txt
var names string

// Known reports whether name is in the list of known top-level nixpkgs names. The
// list is sorted, so a binary search over the text needs no other index.
func Known(name string) bool {
	lo, hi := 0, len(names) // both at the start of a line
	for lo < hi {
		start := lo + strings.LastIndexByte(names[lo:(lo+hi)/2], '\n') + 1
		line, _, _ := strings.Cut(names[start:hi], "\n")
		switch c := strings.Compare(line, name); {
		case c == 0:
			return true
		case c < 0:
			lo = start + len(line) + 1
		default:
			hi = start
		}
	}
	return false
}

// Misspelled reports whether name is in neither the index nor the list of known
// top-level nixpkgs names. It cannot judge nested names, because no list of those
// exists.
func (ix *Index) Misspelled(name string) bool {
	_, ok := ix.node([]string{name})
	return !ok && !Known(name)
}
