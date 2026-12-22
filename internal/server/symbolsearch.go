package server

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// workspaceSymbolCap bounds the number of symbols returned for one
// workspace/symbol query; workspaces can be large and the client only shows a
// handful at a time.
const workspaceSymbolCap = 128

type workspaceSymbolParams struct {
	Query string `json:"query"`
}

// symbolSearch is what the server keeps between two searches.
type symbolSearch struct {
	names symbols.Index

	mu   sync.Mutex
	tidy *time.Timer // clears large and gives memory back once the user stops typing
	// large holds the large files with their symbols, by path. Scanning them for
	// each letter would take most of the time.
	large map[string]fileSymbols
}

// typingPause is how long after a search the user has stopped typing.
const typingPause = 5 * time.Second

// fileSymbols is a closed file with all its symbols.
type fileSymbols struct {
	stamp symbols.Stamp
	src   []byte
	all   []symbols.Symbol
}

// done plans to give the memory of a search back. An editor searches again with
// every letter, and only the last of those searches needs it.
func (s *symbolSearch) done() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tidy != nil {
		s.tidy.Reset(typingPause)
		return
	}
	s.tidy = time.AfterFunc(typingPause, func() {
		s.mu.Lock()
		s.large = nil
		s.mu.Unlock()
		freeMemory()
	})
}

// file reads the closed file at path, unless it is a large one that is still here.
// It is not sure when only the tree can tell the symbols.
func (s *symbolSearch) file(ctx context.Context, path string, stamp symbols.Stamp) (file fileSymbols, sure bool, err error) {
	s.mu.Lock()
	file = s.large[path]
	s.mu.Unlock()
	if file.stamp == stamp {
		return file, true, nil
	}
	file = fileSymbols{stamp: stamp}
	if file.src, err = vfs.ReadRegular(path); err != nil {
		return file, true, nil // it is gone
	}
	sure, err = symbols.Scan(ctx, file.src, func(symbol symbols.Symbol) { file.all = append(file.all, symbol) })
	if sure && len(file.src) >= largeFile {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.large == nil {
			s.large = make(map[string]fileSymbols)
		}
		s.large[path] = file
	}
	return file, sure, err
}

// workspaceSymbol answers workspace/symbol with the let, rec and attr bindings of
// the workspace files whose name contains the query. Equal names come first, then
// names that begin with the query, then the rest, each in the order of the files.
//
// Three things keep it from reading the whole workspace. The signatures from the
// index pass tell which files can match, and how well. Reading stops once no
// other file can change the answer. And a file is only parsed if its tokens alone
// do not tell its symbols.
func (h *Handler) workspaceSymbol(ctx context.Context, params json.RawMessage) (any, error) {
	decoded, err := decode[workspaceSymbolParams]("workspace/symbol", params)
	if err != nil {
		return nil, err
	}
	snap := h.snapshot(ctx)
	if snap.Disk == nil {
		return []SymbolInformation{}, nil
	}
	defer h.symbols.done()
	s := nameSearch{snap: snap, kept: &h.symbols, query: symbols.NewQuery(decoded.Query), files: snap.Disk.Files}
	if err := s.run(ctx); err != nil {
		return nil, err
	}
	found := make([]SymbolInformation, len(s.hits))
	for i, hit := range s.hits {
		found[i] = hit.symbol
		found[i].Location.URI = address(snap, s.files[hit.file]).URI
	}
	return found, nil
}

// nameSearch is one run of a query.
type nameSearch struct {
	snap  *Snapshot
	kept  *symbolSearch
	query *symbols.Query
	files []string

	stamps []symbols.Stamp // of the files, 0 for one that is open or gone
	ranks  []uint8         // the best rank a file can have, or Unknown
	hits   []symbolHit     // the best ones so far, sorted
}

type symbolHit struct {
	rank, file int
	symbol     SymbolInformation
}

func compareHits(a, b symbolHit) int {
	return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.file, b.file))
}

func (s *nameSearch) run(ctx context.Context) error {
	if err := s.stat(ctx); err != nil {
		return err
	}
	s.ranks = s.kept.names.Ranks(s.files, s.stamps, s.query)
	for i, path := range s.files {
		if s.stamps[i] == 0 && s.snap.Open[path] == nil {
			s.ranks[i] = symbols.NoMatch
		}
	}

	// First the files that can have a name of the best rank, then the next. The
	// hits of a file are all collected at once, whatever their rank.
	for rank := range symbols.NoMatch {
		var batch []int
		size := 2 * runtime.GOMAXPROCS(0)
		for i := range s.files {
			if int(s.ranks[i]) == rank || rank == symbols.Exact && s.ranks[i] == symbols.Unknown {
				batch = append(batch, i)
			}
			if len(batch) < size && (i < len(s.files)-1 || len(batch) == 0) {
				continue
			}
			if err := s.read(ctx, batch); err != nil {
				return err
			}
			// No file that is left can come before the last hit.
			if len(s.hits) == workspaceSymbolCap && compareHits(s.hits[len(s.hits)-1], symbolHit{rank: rank, file: i}) <= 0 {
				return nil
			}
			batch, size = batch[:0], min(2*size, 512)
		}
	}
	return ctx.Err()
}

// stat takes the stamps of all closed files. An edit that nobody has reported yet
// shows in them.
func (s *nameSearch) stat(ctx context.Context) error {
	s.stamps = make([]symbols.Stamp, len(s.files))
	const chunk = 256
	return parallel(ctx, (len(s.files)+chunk-1)/chunk, func(n int) error {
		for i := n * chunk; i < min(len(s.files), (n+1)*chunk); i++ {
			if s.snap.Open[s.files[i]] == nil {
				if info, err := os.Stat(s.files[i]); err == nil {
					s.stamps[i] = symbols.StampOf(info)
				}
			}
		}
		return nil
	})
}

// read adds the hits of the files with these indexes.
func (s *nameSearch) read(ctx context.Context, batch []int) error {
	found := make([][]symbolHit, len(batch))
	err := parallel(ctx, len(batch), func(n int) (err error) {
		found[n], err = s.file(ctx, batch[n])
		return err
	})
	if err != nil {
		return err
	}
	s.hits = slices.Concat(append(found, s.hits)...)
	slices.SortStableFunc(s.hits, compareHits)
	s.hits = slices.Clone(s.hits[:min(len(s.hits), workspaceSymbolCap)])
	return nil
}

// file returns the best hits of one file, in the order of their ranges. A file
// that cannot be read has none.
func (s *nameSearch) file(ctx context.Context, i int) ([]symbolHit, error) {
	path := s.files[i]
	if doc := s.snap.Open[path]; doc != nil {
		return s.parsed(ctx, i, doc.File)
	}
	if s.ranks[i] != symbols.Unknown {
		file, sure, err := s.kept.file(ctx, path, s.stamps[i])
		if sure || err != nil {
			return s.scanned(i, file), err
		}
	}

	var stamp symbols.Stamp
	if info, err := os.Stat(path); err == nil {
		stamp = symbols.SettledStamp(info)
	}
	content, leave, err := closedFiles.read(ctx, path)
	if err != nil {
		return nil, ctx.Err()
	}
	defer leave()
	file := facts.NewFile(content).In(s.snap.Dialect)
	hits, err := s.parsed(ctx, i, file)
	if err != nil || len(hits) == 0 || stamp == 0 {
		return hits, err
	}
	// The tree is there now, so the next search can do without it.
	tree, err := file.Tree(ctx)
	if err != nil || tree.Root().HasError() {
		return hits, ctx.Err()
	}
	bindings, err := file.Scopes(ctx)
	if err == nil {
		s.kept.names.Put(s.files, path, stamp, symbols.Sign(bindings, content))
	}
	return hits, ctx.Err()
}

// parsed returns the best hits of file i from its tree.
func (s *nameSearch) parsed(ctx context.Context, i int, file *facts.File) ([]symbolHit, error) {
	if !s.query.MayBeIn(file.Content()) {
		return nil, ctx.Err()
	}
	bindings, err := file.Scopes(ctx)
	if err != nil {
		return nil, ctx.Err() // one bad file must not hide the others
	}
	var hits []symbolHit
	symbols.Of(bindings, func(name string, b *scopes.Binding) {
		if rank := s.query.Rank([]byte(name)); rank < symbols.NoMatch {
			hits = append(hits, newHit(rank, i, name, b.Kind == scopes.LetBinding, b.NameRange))
		}
	})
	slices.SortStableFunc(hits, func(a, b symbolHit) int {
		x, y := a.symbol.Location.Range, b.symbol.Location.Range
		switch {
		case a.rank != b.rank:
			return cmp.Compare(a.rank, b.rank)
		case protocolRangeLess(x, y):
			return -1
		case protocolRangeLess(y, x):
			return 1
		}
		return 0
	})
	// The names share the text of the file, which must not outlive the search.
	hits = slices.Clone(hits[:min(len(hits), workspaceSymbolCap)])
	for i := range hits {
		hits[i].symbol.Name = strings.Clone(hits[i].symbol.Name)
	}
	return hits, nil
}

// scanned returns the best hits of file i, given its symbols.
func (s *nameSearch) scanned(i int, file fileSymbols) []symbolHit {
	type match struct {
		symbols.Symbol
		rank int
	}
	var found []match
	for _, symbol := range file.all {
		if rank := s.query.Rank(symbol.Name); rank < symbols.NoMatch {
			found = append(found, match{symbol, rank})
		}
	}
	if len(found) == 0 {
		return nil
	}
	slices.SortFunc(found, func(a, b match) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.Start, b.Start))
	})
	found = found[:min(len(found), workspaceSymbolCap)]
	hits := make([]symbolHit, len(found))
	positions := textpos.NewIndex(file.src)
	for n, m := range found {
		r := syntax.Range{Start: positions.PositionAt(m.Start), End: positions.PositionAt(m.End)}
		hits[n] = newHit(m.rank, i, string(m.Name), m.Variable, r)
	}
	return hits
}

func newHit(rank, file int, name string, variable bool, r syntax.Range) symbolHit {
	kind := symbolKindField
	if variable {
		kind = symbolKindVariable
	}
	return symbolHit{rank, file, SymbolInformation{Name: name, Kind: kind, Location: Location{Range: toProtocolRange(r)}}}
}

// parallel calls do with 0 to n-1, several at a time. It stops at the first error
// and when ctx ends.
func parallel(ctx context.Context, n int, do func(i int) error) error {
	var next atomic.Int64
	var workers sync.WaitGroup
	errs := make([]error, min(n, runtime.GOMAXPROCS(0)))
	for w := range errs {
		workers.Go(func() {
			for errs[w] == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if errs[w] = ctx.Err(); errs[w] == nil {
					errs[w] = do(i)
				}
			}
		})
	}
	workers.Wait()
	return cmp.Or(errs...)
}

// protocolRangeLess orders protocol ranges by start then end position.
func protocolRangeLess(a, b protocolRange) bool {
	if a.Start.Line != b.Start.Line {
		return a.Start.Line < b.Start.Line
	}
	if a.Start.Character != b.Start.Character {
		return a.Start.Character < b.Start.Character
	}
	if a.End.Line != b.End.Line {
		return a.End.Line < b.End.Line
	}
	return a.End.Character < b.End.Character
}
