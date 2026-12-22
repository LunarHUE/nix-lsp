package syntax

import "slices"

// Target is a stretch of source that an edit may remove. The fields are
// unexported so that EditTarget is the only way to make one: every target is a
// node the parser read without error.
type Target struct{ start, end int }

// Start returns the byte offset where the target starts.
func (t Target) Start() int { return t.start }

// End returns the byte offset just past the target.
func (t Target) End() int { return t.end }

// EditTarget returns n as a removable target. It reports false when n holds a
// syntax error or lacks its ';', because recovery may then have pulled a
// neighbour into n's range.
func (n Node) EditTarget() (Target, bool) {
	if n.IsZero() || n.IsMissing() || n.HasError() {
		return Target{}, false
	}
	if isBindingEntry(n.Kind()) {
		children := rawChildren(n)
		if len(children) == 0 || children[len(children)-1].Kind() != ";" {
			return Target{}, false
		}
	}
	return Target{start: n.StartByte(), end: n.EndByte()}, true
}

// FormalSlot is a place for one more formal in a function's `{ ... }` parameter
// list. Like Target it can only come from a node without errors, and it holds no
// node, so it can be kept.
type FormalSlot struct {
	at    int
	bound []string
}

// Offset returns the end of the last formal, or 0 for the zero FormalSlot.
func (s FormalSlot) Offset() int { return s.at }

// Accepts reports whether name can be added there: it must be writable without
// quotes, and not bound by the function already.
func (s FormalSlot) Accepts(name string) bool {
	return s.at > 0 && IsPlainAttr(name) && !slices.Contains(s.bound, name)
}

// FormalSlot returns the slot after the last formal of n, a formals node. It
// reports false when n holds a syntax error or no formal.
func (n Node) FormalSlot() (FormalSlot, bool) {
	if n.Kind() != "formals" || n.HasError() {
		return FormalSlot{}, false
	}
	var s FormalSlot
	if universal := n.Parent().ChildByFieldName("universal"); !universal.IsZero() {
		s.bound = append(s.bound, universal.Text())
	}
	for _, child := range n.NamedChildren() {
		if child.Kind() == "formal" {
			s.bound = append(s.bound, child.ChildByFieldName("name").Text())
			s.at = child.EndByte()
		}
	}
	if s.at == 0 {
		return FormalSlot{}, false
	}
	return s, true
}
