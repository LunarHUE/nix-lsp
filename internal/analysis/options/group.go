package options

import "github.com/wesleybaldwin/nix-lsp/internal/dataset/table"

// Group describes the set of options at path that is not an option itself: how many
// options are in it, at any depth, and the first names in it, one more than limit if
// there are more. It returns 0 for anything else.
func (ix *Index) Group(path []string, limit int) (int, []string) {
	if ix == nil {
		return 0, nil
	}
	n, ok := find(ix.table.Root(), path, func(n table.Node) bool {
		_, isOption := n.Record()
		return !isOption && n.HasChildren()
	})
	if !ok {
		return 0, nil
	}
	var names []string
	for name := range n.Children("") {
		if isPlaceholder(name) {
			continue
		}
		if names = append(names, name); len(names) > limit {
			break
		}
	}
	return n.Nested(), names
}
