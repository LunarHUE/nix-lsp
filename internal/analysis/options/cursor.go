package options

import "github.com/wesleybaldwin/nix-lsp/internal/dataset/table"

// cursor.go exposes a minimal read-only descent over the option trie for the
// dataset unknown-option diagnostic (internal/analysis/datadiag). That walk moves
// along a binding attrpath segment by segment and must, at each node, tell a group
// (interior, no doc) from an option leaf, spot a wildcard that
// swallows an arbitrary instance segment, and read the concrete child names to
// suggest a correction. Lookup and Children answer whole-path questions with
// wildcard backtracking, which is the wrong shape for a deterministic
// step-by-step walk, so this Cursor is offered alongside them.

// Cursor is a read-only position at one node of the option trie. Its zero value
// is unusable; obtain the root with Index.Root and move with Child or Wildcard.
type Cursor struct {
	ix *Index
	n  table.Node
}

// Root returns a cursor at the trie root, reporting ok=false when the index is
// nil or comes from With, whose changes a Cursor does not see. nil-receiver safe.
func (ix *Index) Root() (Cursor, bool) {
	if ix == nil || ix.overlay != nil {
		return Cursor{}, false
	}
	return Cursor{ix, ix.table.Root()}, true
}

// HasDoc reports whether this node documents a concrete option, i.e. it is an
// option leaf or a freeform/attrsOf option whose value shape is open. The
// unknown-option walk stops here: segments beyond a documented option are normal
// values, never unknown options.
func (c Cursor) HasDoc() bool {
	_, ok := c.n.Record()
	return ok
}

// Type returns the type description of the option at this node.
func (c Cursor) Type() (string, bool) {
	rec, ok := c.n.Record()
	if !ok {
		return "", false
	}
	return c.ix.table.Label(rec), true
}

// Wildcard returns the cursor reached through this node's placeholder child
// ("<name>", "<config-name>", "*"), reporting ok=false when it has none. Such a
// node accepts an arbitrary instance segment (a service name, a user name), so
// the walk descends through it without validating that segment against a fixed
// vocabulary.
func (c Cursor) Wildcard() (Cursor, bool) {
	wild := wildcards(c.n)
	if len(wild) == 0 {
		return Cursor{}, false
	}
	return Cursor{c.ix, wild[0]}, true
}

// Child returns the cursor for the concrete child named seg, reporting ok=false
// when no such child exists.
func (c Cursor) Child(seg string) (Cursor, bool) {
	child, ok := c.n.Child(seg)
	return Cursor{c.ix, child}, ok
}

// ChildNames returns this node's concrete child segment names in order. The
// unknown-option walk uses them as the candidate set for a did-you-mean
// suggestion.
func (c Cursor) ChildNames() []string {
	var names []string
	for name := range c.n.Children("") {
		if !isPlaceholder(name) {
			names = append(names, name)
		}
	}
	return names
}
