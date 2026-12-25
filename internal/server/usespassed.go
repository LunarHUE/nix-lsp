package server

import (
	"context"
	"slices"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedUseSearch finds the uses of an attribute in the files that get the set with it as
// an argument. It asks for the place of each name, so that both directions agree.
type passedUseSearch struct {
	name   string
	at     definitionPlace // file is not set
	loaded []string        // the files that may get it, sorted

	mu     sync.Mutex // guards search, which keeps the parsed callers for all files
	search *passedSearch
}

// passedUses returns the search for the attribute that def defines in the file from.
func (h *Handler) passedUses(ctx context.Context, doc, from *document, def attrDefinition) *passedUseSearch {
	s := &passedUseSearch{name: def.name, at: definitionPlace{path: from.path, r: def.r}, search: h.passedSearch(ctx, doc)}
	s.loaded = s.search.loadedBy(from.path)
	return s
}

// loadedBy returns the files that path calls with an argument, and those that these call,
// and so on. There are none if there are too many to read.
func (s *passedSearch) loadedBy(path string) (loaded []string) {
	for next := []string{path}; len(next) > 0; next = next[1:] {
		in := s.read(next[0])
		if in == nil {
			continue
		}
		targets := in.mentions.files(s.doc.state.Files)
		if len(targets) > maxMentions {
			return nil
		}
		for _, target := range targets {
			if s.ctx.Err() != nil {
				return nil
			}
			at, known := slices.BinarySearch(loaded, target)
			if known || target == path || s.doc.state.IsFlake(target) {
				continue
			}
			list := s.callersIn(next[0], target)
			if !list.known || !slices.ContainsFunc(list.calls, func(c knownCall) bool { return len(c.sets) > 0 }) {
				continue
			}
			if len(loaded) == maxMentions {
				return nil
			}
			loaded, next = slices.Insert(loaded, at, target), append(next, target)
		}
	}
	return loaded
}

func (s *passedUseSearch) names() []string { return []string{s.name} }

func (s *passedUseSearch) mayUse(path string, _ []byte) bool {
	_, is := slices.BinarySearch(s.loaded, path)
	return is
}

func (s *passedUseSearch) find(ctx context.Context, doc *document) ([]use, error) {
	names, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var ranges []syntax.Range
	for p, uses := range names.ParameterUses(doc.tree, s.name) {
		if place := s.search.place(doc.path, p, nil); place.found && place.path == s.at.path && place.r == s.at.r {
			ranges = append(ranges, uses...)
		}
	}
	return usesAt(doc, ranges), ctx.Err()
}
