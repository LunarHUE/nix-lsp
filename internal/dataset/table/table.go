// Package table holds a large set of documented names in little memory. A name is
// a path of segments. Each record has a short label, readable at once, and a body
// that stays compressed until someone asks for it.
//
// A Table is its own file format: every lookup reads the encoded bytes in place.
// Opening a cached one is a checksum, and it keeps no second copy of anything.
package table

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"iter"
	"slices"
	"sort"
	"strings"
)

// sep joins the segments of a key. It sorts before every other byte, so a name
// comes right before everything nested under it, and a group is one run of keys.
const sep = "\x00"

// afterNested, added to a name, sorts after everything nested under it.
const afterNested = "\x01"

// blockLen is the number of bodies compressed together. More of them compress
// better, but reading one body decompresses its whole block.
const blockLen = 64

var order = binary.LittleEndian

// Table is an immutable set of records in key order.
type Table struct {
	data   []byte
	keys   column
	labels column
	blocks column // compressed runs of blockLen bodies, in the order they were added
	added  []byte // per record, a uint32: its position in the order they were added
}

// column is a list of byte strings: their text, and a uint32 end offset for each.
type column struct{ ends, text []byte }

func (c column) at(i int) []byte {
	start := uint32(0)
	if i > 0 {
		start = order.Uint32(c.ends[4*i-4:])
	}
	return c.text[start:order.Uint32(c.ends[4*i:])]
}

// Open reads the encoded form that Bytes returned and keeps data.
func Open(data []byte) (*Table, error) {
	body := len(data) - crc32.Size
	if body < 3*8 || crc32.ChecksumIEEE(data[:body]) != order.Uint32(data[body:]) {
		return nil, errors.New("table: damaged data")
	}
	t := &Table{data: data}
	// The checksum vouches for the lengths and offsets from here on.
	rest := data[:body]
	for _, c := range []*column{&t.keys, &t.labels, &t.blocks} {
		ends, text := 4*int(order.Uint32(rest)), int(order.Uint32(rest[4:]))
		rest = rest[8:]
		c.ends, c.text, rest = rest[:ends], rest[ends:ends+text], rest[ends+text:]
	}
	t.added = rest
	return t, nil
}

// Bytes returns the encoded form. The caller must not change it.
func (t *Table) Bytes() []byte { return t.data }

// Len is the number of records.
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	return len(t.keys.ends) / 4
}

// Path returns the segments of record i's name.
func (t *Table) Path(i int) []string { return strings.Split(string(t.keys.at(i)), sep) }

// Label returns the label of record i.
func (t *Table) Label(i int) string { return string(t.labels.at(i)) }

// Body decompresses the body of record i.
func (t *Table) Body(i int) []byte {
	pos := int(order.Uint32(t.added[4*i:]))
	block, _ := io.ReadAll(flate.NewReader(bytes.NewReader(t.blocks.at(pos / blockLen))))
	for range pos % blockLen {
		size, n := binary.Uvarint(block)
		block = block[n+int(size):]
	}
	size, n := binary.Uvarint(block)
	return block[n : n+int(size)]
}

// Node is one name and everything nested under it: the records lo to hi, whose
// keys agree up to depth, the offset of the next segment.
type Node struct {
	t             *Table
	lo, hi, depth int
}

// Root returns the node above all names.
func (t *Table) Root() Node { return Node{t: t, hi: t.Len()} }

// Record returns the record of the node's own name, if it has one.
func (n Node) Record() (int, bool) {
	return n.lo, n.lo < n.hi && len(n.t.keys.at(n.lo)) < n.depth
}

// HasChildren reports whether names are nested under this one.
func (n Node) HasChildren() bool { return n.first() < n.hi }

// Nested returns how many records are below the node, at any depth.
func (n Node) Nested() int { return n.hi - n.first() }

// first is the first record nested under the node's name.
func (n Node) first() int {
	if i, ok := n.Record(); ok {
		return i + 1
	}
	return n.lo
}

// search returns the first record from i on whose remaining key is at least rest.
func (n Node) search(i int, rest string) int {
	return i + sort.Search(n.hi-i, func(k int) bool { return string(n.t.keys.at(i + k)[n.depth:]) >= rest })
}

// Child returns the node one segment down.
func (n Node) Child(name string) (Node, bool) {
	first := n.first()
	lo := n.search(first, name)
	child := Node{t: n.t, lo: lo, hi: n.search(lo, name+afterNested), depth: n.depth + len(name) + len(sep)}
	return child, child.lo < child.hi
}

// Children yields the names one segment down that start with prefix, in order.
func (n Node) Children(prefix string) iter.Seq2[string, Node] {
	return func(yield func(string, Node) bool) {
		for i := n.search(n.first(), prefix); i < n.hi; {
			rest := string(n.t.keys.at(i)[n.depth:])
			if !strings.HasPrefix(rest, prefix) {
				return
			}
			name, _, _ := strings.Cut(rest, sep)
			end := n.search(i, name+afterNested)
			if !yield(name, Node{t: n.t, lo: i, hi: end, depth: n.depth + len(name) + len(sep)}) {
				return
			}
			i = end
		}
	}
}

// Builder collects records in any order. Its zero value is ready to use.
type Builder struct {
	keys, labels, blocks builderColumn
	block                []byte // bodies not compressed yet, each after its length
	zip                  *flate.Writer
}

type builderColumn struct {
	ends []uint32
	text []byte
}

func (c *builderColumn) close() { c.ends = append(c.ends, uint32(len(c.text))) }

// Write appends to the current entry; close ends it.
func (c *builderColumn) Write(p []byte) (int, error) {
	c.text = append(c.text, p...)
	return len(p), nil
}

func (c *builderColumn) at(i uint32) []byte {
	start := uint32(0)
	if i > 0 {
		start = c.ends[i-1]
	}
	return c.text[start:c.ends[i]]
}

// Add adds one record. A later record of the same name replaces an earlier one.
func (b *Builder) Add(path []string, label string, body []byte) {
	for i, seg := range path {
		if i > 0 {
			b.keys.text = append(b.keys.text, sep...)
		}
		b.keys.text = append(b.keys.text, seg...)
	}
	b.keys.close()
	b.labels.text = append(b.labels.text, label...)
	b.labels.close()
	b.block = binary.AppendUvarint(b.block, uint64(len(body)))
	b.block = append(b.block, body...)
	if len(b.keys.ends)%blockLen == 0 {
		b.flush()
	}
}

func (b *Builder) flush() {
	if len(b.block) == 0 {
		return
	}
	// Writes go to memory, so none of these calls can fail.
	if b.zip == nil {
		b.zip, _ = flate.NewWriter(&b.blocks, flate.DefaultCompression)
	} else {
		b.zip.Reset(&b.blocks)
	}
	b.zip.Write(b.block)
	b.zip.Close()
	b.blocks.close()
	b.block = b.block[:0]
}

// Build returns the table. The builder must not be used again.
func (b *Builder) Build() *Table {
	b.flush()
	sorted := make([]uint32, len(b.keys.ends))
	for i := range sorted {
		sorted[i] = uint32(i)
	}
	slices.SortFunc(sorted, func(x, y uint32) int {
		if c := bytes.Compare(b.keys.at(x), b.keys.at(y)); c != 0 {
			return c
		}
		return int(y) - int(x) // the last one added comes first and stays
	})
	sorted = slices.CompactFunc(sorted, func(x, y uint32) bool {
		return bytes.Equal(b.keys.at(x), b.keys.at(y))
	})
	blocks := make([]uint32, len(b.blocks.ends))
	for i := range blocks {
		blocks[i] = uint32(i)
	}

	size := 3*8 + 4*(3*len(sorted)+len(blocks)) + len(b.keys.text) + len(b.labels.text) + len(b.blocks.text) + crc32.Size
	data := make([]byte, 0, size)
	data = b.keys.appendTo(data, sorted)
	data = b.labels.appendTo(data, sorted)
	data = b.blocks.appendTo(data, blocks)
	for _, i := range sorted {
		data = order.AppendUint32(data, i)
	}
	data = order.AppendUint32(data, crc32.ChecksumIEEE(data))
	t, _ := Open(data)
	return t
}

// appendTo encodes the chosen entries as a column that Open reads.
func (c *builderColumn) appendTo(data []byte, entries []uint32) []byte {
	start := len(data)
	data = order.AppendUint32(data, uint32(len(entries)))
	data = order.AppendUint32(data, 0)
	end := uint32(0)
	for _, i := range entries {
		end += uint32(len(c.at(i)))
		data = order.AppendUint32(data, end)
	}
	order.PutUint32(data[start+4:], end)
	for _, i := range entries {
		data = append(data, c.at(i)...)
	}
	return data
}
