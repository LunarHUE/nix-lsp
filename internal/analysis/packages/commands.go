package packages

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"slices"
	"sort"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset/table"
)

// maxCommandPackages bounds the packages kept per command. Some, such as java,
// have dozens.
const maxCommandPackages = 5

// Commands returns the packages whose main program is command, best first. It
// knows only packages at the top level of nixpkgs, and only commands that are
// not also the name of a package there.
func (ix *Index) Commands(command string) []string {
	if ix == nil || !isCommand(command) {
		return nil
	}
	// Each line is a command and its packages, sorted by command.
	text := ix.commands
	line := func(from int) []byte {
		end := bytes.IndexByte(text[from:], '\n')
		return text[from : from+end]
	}
	key := func(from int) string {
		name, _, _ := bytes.Cut(line(from), []byte(" "))
		return string(name)
	}
	start := func(off int) int { return bytes.LastIndexByte(text[:off], '\n') + 1 }
	off := sort.Search(len(text), func(off int) bool { return key(start(off)) >= command })
	if off == len(text) || key(start(off)) != command {
		return nil
	}
	return strings.Fields(string(line(start(off))))[1:]
}

// isCommand reports whether s can be the name of a command. The data has entries
// such as "" and "$".
func isCommand(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r == '$' }) < 0
}

// commandList maps a command to its packages while an index is built.
type commandList map[string][]string

func (c commandList) add(attr, command string) {
	if path := SplitAttr(attr); len(path) == 1 && path[0] != command && isCommand(command) && isCommand(path[0]) {
		c[command] = append(c[command], path[0])
	}
}

// newIndex joins a table and the commands into one piece of memory: the table,
// the command text, then the checksum and the length of that text.
func newIndex(t *table.Table, commands commandList) *Index {
	var names []string
	for command := range commands {
		if n, ok := t.Root().Child(command); ok {
			if _, ok := n.Record(); ok {
				continue
			}
		}
		names = append(names, command)
	}
	slices.Sort(names)
	var text []byte
	for _, command := range names {
		// A variant has a longer name than the package it is made from.
		attrs := commands[command]
		slices.SortFunc(attrs, func(a, b string) int {
			return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
		})
		attrs = slices.Compact(attrs)
		text = append(text, command...)
		for _, attr := range attrs[:min(len(attrs), maxCommandPackages)] {
			text = append(append(text, ' '), attr...)
		}
		text = append(text, '\n')
	}
	data := make([]byte, 0, len(t.Bytes())+len(text)+8)
	data = append(append(data, t.Bytes()...), text...)
	data = binary.LittleEndian.AppendUint32(data, crc32.ChecksumIEEE(text))
	data = binary.LittleEndian.AppendUint32(data, uint32(len(text)))
	ix, err := Open(data)
	if err != nil {
		panic(err) // the bytes were written right above
	}
	return ix
}

// Open restores an Index from what Bytes returned and keeps data.
func Open(data []byte) (*Index, error) {
	damaged := errors.New("packages: the command list is damaged")
	if len(data) < 8 {
		return nil, damaged
	}
	end := len(data) - 8
	size := uint64(binary.LittleEndian.Uint32(data[end+4:]))
	if size > uint64(end) {
		return nil, damaged
	}
	text := data[end-int(size) : end]
	if crc32.ChecksumIEEE(text) != binary.LittleEndian.Uint32(data[end:]) || size > 0 && text[size-1] != '\n' {
		return nil, damaged
	}
	t, err := table.Open(data[:end-int(size)])
	if err != nil {
		return nil, err
	}
	return &Index{table: t, commands: text, data: data}, nil
}
