package server

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
)

// usesfilter.go keeps a search from reading the files that cannot have a use. The
// index pass left the words of each closed file in symbols.Index.

// need is what a file must have for one search to find something in it. It must hold
// for every file in which search.find finds a use.
type need struct {
	words []symbols.Word
	own   string // needs only the words
	// to is what a path of any other file must lead to. If it is empty, the words are
	// enough there too, unless onlyOwn is set.
	to      string
	toWord  symbols.Word
	onlyOwn bool
	among   []string // if set, no other file has a use; sorted
	// option has all names of an option. A file that a caller may pass a part of config to
	// needs only the last one.
	option []symbols.Word
}

func needOf(s search) need {
	var n need
	for _, name := range s.names() {
		n.words = append(n.words, symbols.NameWord(name))
	}
	switch s := s.(type) {
	case fileSearch:
		n.to = s.target
	case *argumentSearch:
		n.to = s.target
		if s.from != nil {
			n.own = s.from.path
		}
	case *passedUseSearch:
		n.among = s.loaded
	case *attrSearch:
		n.own, n.to, n.onlyOwn = s.target, s.target, s.def.path == nil
	case *optionSearch:
		for _, name := range s.loc {
			n.option = append(n.option, symbols.NameWord(name))
		}
	case *outputSearch:
		n.words = append(n.words, symbols.Flake)
	}
	n.toWord = symbols.PathWord(filepath.ToSlash(n.to))
	return n
}

func (n *need) mayBeIn(path string, words symbols.Words) bool {
	for _, word := range n.words {
		if !words.Has(word) {
			return false
		}
	}
	if !words.Has(symbols.Arguments) && slices.ContainsFunc(n.option, func(word symbols.Word) bool { return !words.Has(word) }) {
		return false
	}
	if n.among != nil {
		_, is := slices.BinarySearch(n.among, path)
		return is
	}
	if n.onlyOwn || path == n.own {
		return path == n.own
	}
	if n.to == "" || words.Has(n.toWord) {
		return true
	}
	// From inside a folder, dots are enough: `./.` or `../..`.
	folder := n.to
	if filepath.Base(folder) == "default.nix" {
		folder = filepath.Dir(folder)
	}
	rel, err := filepath.Rel(folder, path)
	return err == nil && filepath.IsLocal(rel) && words.Has(symbols.Dots)
}

// skippable returns, for each of paths, the stamp of the content in which no search
// finds anything, or 0. paths is sorted.
func (d *document) skippable(paths []string, searches []search) []symbols.Stamp {
	if d.names == nil {
		return make([]symbols.Stamp, len(paths))
	}
	needs := make([]need, len(searches))
	for i, s := range searches {
		needs[i] = needOf(s)
	}
	return d.names.Reject(paths, func(path string, words symbols.Words) bool {
		for i := range needs {
			if needs[i].mayBeIn(path, words) {
				return true
			}
		}
		return false
	})
}

// unchanged reports whether path still has the content that stamp stands for. An edit
// that nobody has reported yet shows here.
func unchanged(path string, stamp symbols.Stamp) bool {
	if stamp == 0 {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && symbols.StampOf(info) == stamp
}
