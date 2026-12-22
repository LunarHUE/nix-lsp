package syntax

import (
	"bytes"
	"context"
	"slices"
	"strings"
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	parse := func(parts ...[]byte) <-chan []record {
		done := make(chan []record, 1)
		go func() {
			nodes, _ := parseWhole(ctx, slices.Concat(parts...))
			done <- nodes
		}()
		return done
	}
	stop := func(i int) int {
		if i+1 < len(cuts) {
			return cuts[i+1]
		}
		return end
	}
	piece := func(i int) <-chan []record {
		return parse([]byte("{"), content[cuts[i]:stop(i)], []byte("}"))
	}
	// The first piece is the file without the bindings after the first cut.
	first := <-parse(content[:cuts[0]], content[end:])
	at := bindingsOf(first, open, cuts[0])
	if at < 0 {
		return nil
	}
	insert := first[at].next
	nodes := first[:insert:insert]

	// Pieces are joined in order as they come, so that only a few exist beside the
	// result.
	var started []<-chan []record
	for i := range cuts {
		for next := i + len(started); next < len(cuts) && len(started) < maxPieces; next++ {
			started = append(started, piece(next))
		}
		added := <-started[0]
		started = started[1:]
		// The set must span the piece, so that nothing in the piece closed it early.
		if len(added) == 0 || bindingsOf(added, 0, int(added[0].end)-1) != 3 || added[0].next != added[1].next {
			return nil
		}
		if need := len(nodes) + len(added); need > cap(nodes) {
			// Room for the rest of the file at the density seen so far.
			whole := float64(need) * float64(end-open) / float64(stop(i)-open)
			nodes = slices.Grow(nodes, int(whole*1.05)-len(nodes))
		}
		shift, offset := uint32(cuts[i]-1), int32(len(nodes)-4)
		// The two braces, the root, the set and its binding_set stay out.
		for _, node := range added[4 : len(added)-1] {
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
		nodes[at].end = added[3].end + shift
	}

	// What follows the set moves, and what contains it grows.
	more, longer := int32(len(nodes))-insert, uint32(end-cuts[0])
	nodes[at].next += more
	for i := nodes[at].parent; i >= 0; i = nodes[i].parent {
		nodes[i].next += more
		nodes[i].end += longer
	}
	for _, node := range first[insert:] {
		node.start += longer
		node.end += longer
		node.next += more
		if node.parent >= insert {
			node.parent += more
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
