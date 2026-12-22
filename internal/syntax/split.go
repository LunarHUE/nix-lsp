package syntax

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
)

// pieceSize is the length of the pieces a long attribute set is parsed in.
// tree-sitter needs about 23 bytes of memory per byte of source while it parses,
// so the 16.8 MB hackage-packages.nix in one parse takes 370 MB.
var pieceSize = 512 << 10

// maxPieces limits how many pieces of one file are parsed at a time.
const maxPieces = 4

// parseRecords parses content, a long attribute set piece by piece. The result
// is the same either way.
func parseRecords(ctx context.Context, content []byte) ([]record, error) {
	if len(content) > maxKeptSource {
		defer trimMemory()
	}
	if len(content) > 2*pieceSize {
		if nodes := parsePieces(ctx, content); nodes != nil {
			return nodes, nil
		}
	}
	return parseWhole(ctx, content)
}

// parsePieces parses a file that is mostly one attribute set, laid out with one
// binding after another at the same indentation. It cuts the set between
// bindings, parses each piece as a set of its own, and joins the bindings.
//
// The cuts are guesses from the layout, and the parses check them: every piece
// must be one attribute set of complete bindings without an error. Such pieces
// joined are again a set of complete bindings, and Nix source has only one
// parse. When any check fails the result is nil.
func parsePieces(ctx context.Context, content []byte) []record {
	open, end, cuts := cutBindings(content)
	if len(cuts) == 0 {
		return nil
	}
	// The first piece is the file without the bindings after the first cut.
	pieces := make([][]record, len(cuts))
	var first []record
	limit := make(chan struct{}, maxPieces)
	var group sync.WaitGroup
	parse := func(into *[]record, parts ...[]byte) {
		limit <- struct{}{}
		group.Go(func() {
			*into, _ = parseWhole(ctx, slices.Concat(parts...))
			<-limit
		})
	}
	parse(&first, content[:cuts[0]], content[end:])
	for i, cut := range cuts {
		stop := end
		if i+1 < len(cuts) {
			stop = cuts[i+1]
		}
		parse(&pieces[i], []byte("{"), content[cut:stop], []byte("}"))
	}
	group.Wait()

	at := bindingsOf(first, open, cuts[0])
	if at < 0 {
		return nil
	}
	added := 0
	for _, piece := range pieces {
		// The set must span the piece, so that nothing in the piece closed it early.
		if len(piece) == 0 || bindingsOf(piece, 0, int(piece[0].end)-1) != 3 || piece[0].next != piece[1].next {
			return nil
		}
		// The two braces, the root, the set and its binding_set stay out.
		added += len(piece) - 5
	}

	nodes := make([]record, 0, len(first)+added)
	insert := first[at].next
	nodes = append(nodes, first[:insert]...)
	// The set and what contains it now reach past the added bindings.
	for i := int32(at); i >= 0; i = nodes[i].parent {
		nodes[i].next += int32(added)
		nodes[i].end += uint32(end - cuts[0])
	}
	for i, piece := range pieces {
		shift, offset := uint32(cuts[i]-1), int32(len(nodes)-4)
		for _, node := range piece[4 : len(piece)-1] {
			node.start += shift
			node.end += shift
			node.next += offset
			if node.parent == 3 {
				node.parent = int32(at)
			} else {
				node.parent += offset
			}
			nodes = append(nodes, node)
		}
		nodes[at].end = piece[3].end + shift
	}
	for _, node := range first[insert:] {
		node.start += uint32(end - cuts[0])
		node.end += uint32(end - cuts[0])
		node.next += int32(added)
		if node.parent >= insert {
			node.parent += int32(added)
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// cutBindings looks for the last attribute set that opens and closes at the start
// of a line. It returns the offsets of its braces and of cuts between bindings.
func cutBindings(content []byte) (open, end int, cuts []int) {
	open, end = -1, bytes.LastIndex(content, []byte("\n}"))+1
	for start := 0; start < end; {
		stop := start + bytes.IndexByte(content[start:end], '\n')
		if line := content[start:stop]; len(line) > 0 && line[0] != ' ' && line[0] != '\t' && line[len(line)-1] == '{' {
			open = stop - 1
		}
		start = stop + 1
	}
	if open < 0 {
		return 0, 0, nil
	}
	body := bytes.TrimLeft(content[open+1:end], "\n")
	indent := body[:len(body)-len(bytes.TrimLeft(body, " \t"))]
	for from := open + pieceSize; from < end; {
		semicolon := bytes.Index(content[from:end], []byte(";\n"))
		if semicolon < 0 {
			break
		}
		cut := from + semicolon + 2
		next, ok := bytes.CutPrefix(bytes.TrimLeft(content[cut:end], "\n"), indent)
		// Comments between two pieces would end up in the wrong node.
		if !ok || len(next) == 0 || strings.IndexByte(" \t\r\n#/}", next[0]) >= 0 {
			from = cut - 1
			continue
		}
		cuts = append(cuts, cut)
		from = cut + pieceSize
	}
	return open, end, cuts
}

// bindingsOf returns the index of the binding_set in the attribute set whose
// braces are at open and end, or -1. The binding_set must be the last thing before
// the closing brace, and nodes must be free of errors.
func bindingsOf(nodes []record, open, end int) int {
	if len(nodes) == 0 || nodes[0].flags&flagError != 0 {
		return -1
	}
	names := symbolNames()
	set := slices.IndexFunc(nodes, func(node record) bool {
		return int(node.start) == open && names[node.symbol] == "attrset_expression"
	})
	if set < 0 {
		return -1
	}
	bindings := -1
	for child := int32(set) + 1; child < nodes[set].next; child = nodes[child].next {
		if int(nodes[child].start) == end && nodes[child].next == nodes[set].next && bindings >= 0 && nodes[bindings].next == child {
			return bindings
		}
		if names[nodes[child].symbol] == "binding_set" {
			bindings = int(child)
		}
	}
	return -1
}
