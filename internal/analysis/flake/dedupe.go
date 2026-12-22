package flake

import (
	"maps"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Duplicate is an input that locks its own copy of a repository the flake
// already has as an input. `inputs.<Input>.inputs.<Child>.follows = "<Target>"`
// makes it use that one.
type Duplicate struct {
	Input  *Input
	Child  string
	Target string
}

// Duplicates compares the inputs of every declared input with the declared
// inputs themselves. Both ends must have their own entry in the lock for the
// same repository, so nothing that already follows is reported.
func Duplicates(file *File, lock *Lock) []Duplicate {
	if file == nil || lock == nil {
		return nil
	}
	roots := lock.RootInputs()
	declared := map[string]string{}   // name to source
	bySource := map[string][]string{} // source to names
	for _, input := range file.Inputs {
		source := sourceOf(lock, roots[input.Name])
		if source == "" || input.HasTopFollows {
			continue
		}
		declared[input.Name] = source
		bySource[source] = append(bySource[source], input.Name)
	}
	var found []Duplicate
	for _, input := range file.Inputs {
		ref := roots[input.Name]
		if ref.Key == "" || input.HasTopFollows {
			continue
		}
		children := lock.Nodes[ref.Key].Inputs
		for _, child := range slices.Sorted(maps.Keys(children)) {
			source := sourceOf(lock, children[child])
			if source == "" {
				continue
			}
			target := child
			if declared[child] != source {
				if len(bySource[source]) != 1 {
					continue
				}
				target = bySource[source][0]
			}
			if target == input.Name || roots[target].Key == children[child].Key || declaresChild(input, child) {
				continue
			}
			found = append(found, Duplicate{Input: input, Child: child, Target: target})
		}
	}
	return found
}

func declaresChild(input *Input, child string) bool {
	return slices.ContainsFunc(input.Follows, func(e FollowsEdge) bool { return e.Child == child })
}

// sourceOf names the repository ref is locked to, without its revision, or ""
// when ref follows another input or the lock does not say.
func sourceOf(lock *Lock, ref Ref) string {
	node, ok := lock.Nodes[ref.Key]
	if ref.Key == "" || !ok || node.Locked == nil {
		return ""
	}
	locked := node.Locked
	where := locked.URL
	if locked.Owner != "" && locked.Repo != "" {
		where = strings.ToLower(locked.Owner + "/" + locked.Repo)
	}
	if locked.Type == "" || where == "" {
		return ""
	}
	parts := []string{locked.Type, locked.Host, where, locked.Dir}
	if node.Flake != nil && !*node.Flake {
		parts = append(parts, "not a flake")
	}
	return strings.Join(parts, "\x00")
}

// Slot finds where to write the follows line: after an existing binding, with
// the part of the path that is left to write there. It prefers the innermost
// attribute set that belongs to the input. It reports false when the file says
// anything about the child already, or computes a part that might.
func (d Duplicate) Slot(tree *syntax.Tree) (after syntax.Target, path []string, ok bool) {
	top := topLevelAttrset(tree)
	if top.IsZero() || top.HasError() {
		return syntax.Target{}, nil, false
	}
	s := slotSearch{goal: []string{"inputs", d.Input.Name, "inputs", d.Child}}
	// Depth 2 means the binding is about this input.
	if !s.search(top, 0) || s.depth < 2 {
		return syntax.Target{}, nil, false
	}
	after, ok = s.after.EditTarget()
	return after, append(s.goal[s.from:], "follows"), ok
}

type slotSearch struct {
	goal  []string
	after syntax.Node
	from  int // how much of goal the set holding after stands for
	depth int // how much of goal after shares
}

// search looks through set, which stands for goal[:from]. It reports false when
// goal is set there or might be.
func (s *slotSearch) search(set syntax.Node, from int) bool {
	rest := s.goal[from:]
	for _, entry := range set.Entries() {
		if entry.Kind() != "binding" {
			names, ok := syntax.StaticPath(entry.ChildByFieldName("attrs"))
			if !ok || slices.Contains(names, rest[0]) {
				return false
			}
			continue
		}
		path, ok := syntax.StaticPath(entry.ChildByFieldName("attrpath"))
		if !ok {
			return false
		}
		shared := 0
		for shared < min(len(path), len(rest)) && path[shared] == rest[shared] {
			shared++
		}
		if shared == len(rest) {
			return false
		}
		if depth := from + shared; depth > s.depth || depth == s.depth && from >= s.from {
			s.after, s.from, s.depth = entry, from, depth
		}
		if shared < len(path) {
			continue
		}
		value := unwrapParen(entry.ChildByFieldName("expression"))
		switch value.Kind() {
		case "attrset_expression", "rec_attrset_expression":
			if !s.search(value, from+shared) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
