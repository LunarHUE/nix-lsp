package options

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset/table"
)

// overlay.go changes a few options of an Index without building all of it again.

// overlay has what differs from the table of an Index.
type overlay struct {
	over    *Index          // the options that are new or different
	changed map[string]bool // their paths, and those of the options that are gone
	hidden  int             // how many of these the table has
}

// Key returns path as one string that no other path has.
func Key(path []string) string { return strings.Join(path, "\x00") }

// With returns an Index that differs from ix in the options with the paths changed, as
// Key returns them. docs has those that still exist. It ignores the changes of an
// earlier With, so changed has to include them.
func (ix *Index) With(docs []Doc, changed map[string]bool) *Index {
	if ix == nil {
		return New(docs)
	}
	next := &Index{table: ix.table, overlay: &overlay{over: New(docs), changed: changed}}
	for key := range changed {
		if tableHas(ix.table, strings.Split(key, "\x00")) {
			next.hidden++
		}
	}
	return next
}

func tableHas(t *table.Table, path []string) bool {
	n := t.Root()
	for _, name := range path {
		child, ok := n.Child(name)
		if !ok {
			return false
		}
		n = child
	}
	_, ok := n.Record()
	return ok
}

// option returns the number of the option at n, if the overlay does not replace it.
func (ix *Index) option(n table.Node) (int, bool) {
	rec, ok := n.Record()
	if ok && ix.overlay != nil && ix.changed[Key(ix.table.Path(rec))] {
		return 0, false
	}
	return rec, ok
}

// alive reports whether an option at n or below it is left.
func (ix *Index) alive(n table.Node) bool {
	if ix.overlay == nil {
		return true // a table has no node without an option
	}
	_, ok := ix.option(n)
	return ok || ix.aliveBelow(n)
}

func (ix *Index) aliveBelow(n table.Node) bool {
	if ix.overlay == nil {
		return n.HasChildren()
	}
	for _, child := range n.Children("") {
		if ix.alive(child) {
			return true
		}
	}
	return false
}

// mergeChildren joins two sorted lists. What b says of an option counts.
func mergeChildren(a, b []Child) []Child {
	for _, child := range b {
		i, ok := slices.BinarySearchFunc(a, child.Name, func(c Child, name string) int { return strings.Compare(c.Name, name) })
		if !ok {
			a = slices.Insert(a, i, child)
			continue
		}
		a[i].HasChildren = a[i].HasChildren || child.HasChildren
		if child.IsOption {
			a[i].IsOption, a[i].Type = true, child.Type
		}
	}
	return a
}
