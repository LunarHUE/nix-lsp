package table

import (
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// build adds a record per dotted name, in the given order, with the name as its
// label and a body of varying size.
func build(names ...string) *Table {
	var b Builder
	for i, name := range names {
		b.Add(strings.Split(name, "."), name, body(name, i))
	}
	return b.Build()
}

func body(name string, i int) []byte { return []byte(strings.Repeat(name, i%7)) }

func TestRecordsSurviveSortingAndReopening(t *testing.T) {
	var names []string
	for i := range 5*blockLen + 3 {
		names = append(names, fmt.Sprintf("set%d.p%d", i%10, (i*7919)%1000))
	}
	reopened, err := Open(build(names...).Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Len() != len(names) {
		t.Fatalf("Len = %d, want %d", reopened.Len(), len(names))
	}
	for i, name := range names {
		set, p, _ := strings.Cut(name, ".")
		group, _ := reopened.Root().Child(set)
		node, _ := group.Child(p)
		rec, ok := node.Record()
		if !ok {
			t.Fatalf("%s is missing", name)
		}
		if got := reopened.Label(rec); got != name {
			t.Errorf("label of %s = %s", name, got)
		}
		if got := strings.Join(reopened.Path(rec), "."); got != name {
			t.Errorf("path of %s = %s", name, got)
		}
		if got := reopened.Body(rec); string(got) != string(body(name, i)) {
			t.Errorf("body of %s = %q", name, got)
		}
	}
}

func TestLaterRecordReplacesEarlier(t *testing.T) {
	var b Builder
	b.Add([]string{"a"}, "old", []byte("old body"))
	b.Add([]string{"b"}, "", nil)
	b.Add([]string{"a"}, "new", []byte("new body"))
	table := b.Build()
	node, _ := table.Root().Child("a")
	rec, ok := node.Record()
	if !ok || table.Len() != 2 || table.Label(rec) != "new" || string(table.Body(rec)) != "new body" {
		t.Errorf("%d records, a = %q %q", table.Len(), table.Label(rec), table.Body(rec))
	}
}

// Names around the separator's neighbors in byte order must not leak into a group.
func TestChildren(t *testing.T) {
	table := build("a-b", "a", "a.y", "a.x.z", "a.x", "ab", "b.c", "a!")
	list := func(n Node, prefix string) string {
		var out []string
		for name, child := range n.Children(prefix) {
			if _, ok := child.Record(); !ok {
				name = "(" + name + ")"
			}
			if child.HasChildren() {
				name += "."
			}
			out = append(out, name)
		}
		return strings.Join(out, " ")
	}
	root := table.Root()
	a, _ := root.Child("a")
	b, _ := root.Child("b")
	x, _ := a.Child("x")
	for _, tt := range []struct {
		node         Node
		prefix, want string
	}{
		{root, "", "a. a! a-b ab (b)."},
		{root, "a-", "a-b"},
		{root, "zz", ""},
		{a, "", "x. y"},
		{a, "y", "y"},
		{b, "", "c"},
		{x, "", "z"},
	} {
		if got := list(tt.node, tt.prefix); got != tt.want {
			t.Errorf("Children(%q) = %q, want %q", tt.prefix, got, tt.want)
		}
	}
	for _, name := range []string{"", "c", "a.", "A", "a-"} {
		if _, ok := root.Child(name); ok {
			t.Errorf("Child(%q) exists", name)
		}
	}
}

func TestEmptyTable(t *testing.T) {
	var none *Table
	for name, table := range map[string]*Table{"nil": none, "built": build()} {
		if got := maps.Collect(table.Root().Children("")); table.Len() != 0 || len(got) != 0 {
			t.Errorf("%s table has %d records, children %v", name, table.Len(), got)
		}
		if _, ok := table.Root().Record(); ok {
			t.Errorf("%s table has a root record", name)
		}
	}
}

// Every damaged byte and every cut must be an error, never a panic or a table
// with wrong contents.
func TestOpenRejectsDamage(t *testing.T) {
	whole := build("a", "a.b", "c").Bytes()
	for i := range whole {
		if _, err := Open(whole[:i]); err == nil {
			t.Errorf("opened a table cut to %d of %d bytes", i, len(whole))
		}
		bad := slices.Clone(whole)
		bad[i] ^= 0x40
		if _, err := Open(bad); err == nil {
			t.Errorf("opened a table with byte %d changed", i)
		}
	}
	if _, err := Open(make([]byte, 4)); err == nil {
		t.Error("opened four zero bytes")
	}
	if _, err := Open(binary.LittleEndian.AppendUint32(slices.Clone(whole), 0)); err == nil {
		t.Error("opened a table with bytes after it")
	}
}
