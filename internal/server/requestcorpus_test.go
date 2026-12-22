package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	requestTime    = 40 * time.Second
	requestFiles   = 12 // of each repository
	requestPlaces  = 10 // in each version of a file
	requestMaxSize = 64 << 10
	requestMaxCPU  = 1000 // milliseconds of processor time
)

// TestCorpusRequests asks for everything an editor asks for, at random places in
// files of the corpus and in the same files with something deleted. It checks what
// has to hold for any answer: no panic, no error, not slow, ranges inside the file,
// edits that apply and parse, and the same answer from a server that was asked
// something else before. NIXLS_SEED picks other places. NIXLS_SAMPLES names a file
// for the answers, to judge them by hand.
func TestCorpusRequests(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the corpus gate")
	}
	var pins corpusPins
	readCorpusJSON(t, "pins.json", &pins)
	optionsIndex, packagesIndex := loadCorpusData(t, corpus, pins)
	seed, _ := strconv.ParseInt(os.Getenv("NIXLS_SEED"), 10, 64)
	c := &requestChecker{
		T: t, random: rand.New(rand.NewSource(seed)), count: map[string]int{}, samples: io.Discard,
		nixpkgs: filepath.Join(corpus, "repos", "NixOS__nixpkgs"),
		options: openedStore(optionsSpec, optionsIndex), packages: openedStore(packagesSpec, packagesIndex),
	}
	defer c.options.Close()
	defer c.packages.Close()
	if name := os.Getenv("NIXLS_SAMPLES"); name != "" {
		file, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		c.samples = file
	}

	repos := slices.Sorted(maps.Keys(pins.Repos))
	c.random.Shuffle(len(repos), func(i, j int) { repos[i], repos[j] = repos[j], repos[i] })
	start, before := time.Now(), heapInUse()
	for _, repo := range repos {
		// Listing all of nixpkgs takes longer than this test has.
		if repo == "NixOS__nixpkgs" || time.Since(start) > requestTime {
			continue
		}
		c.repository(filepath.Join(corpus, "repos", repo))
	}
	if grown := heapInUse() - before; grown > 32<<20 {
		t.Errorf("%d MB more in use after every file is closed", grown>>20)
	}
	for _, what := range slices.Sorted(maps.Keys(c.count)) {
		t.Logf("%7d %s", c.count[what], what)
	}
	t.Logf("%7d ms for the slowest answer, %s", c.slowest, c.slowestAt)
}

// openedStore returns a store that has loaded index. The caller closes it.
func openedStore[T dataset.Index](spec dataset.Spec[T], index T) *dataset.Store[T] {
	spec.Decode = func(body io.Reader) (T, error) {
		_, err := io.Copy(io.Discard, body)
		return index, err
	}
	store := dataset.New(spec, nil, "", func() {})
	store.WantFile(filepath.Join(corpusTestdata, "pins.json"))
	for store.Snapshot() == nil {
		time.Sleep(time.Millisecond)
	}
	return store
}

func heapInUse() int {
	debug.FreeOSMemory()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int(stats.HeapAlloc)
}

type requestChecker struct {
	*testing.T
	random    *rand.Rand
	nixpkgs   string
	options   *dataset.Store[*options.Index]
	packages  *dataset.Store[*packages.Index]
	count     map[string]int
	samples   io.Writer
	slowest   int
	slowestAt string
}

// asked is a question and the answer to it.
type asked struct {
	method string
	params json.RawMessage
	where  string
	answer string
}

func (c *requestChecker) repository(root string) {
	c.Helper()
	first, second := c.server(root), c.server(root)
	defer first.close()
	defer second.close()
	state := first.handler.session.Snapshot().Disk
	if state == nil {
		return
	}
	c.count["repositories"]++
	files := slices.DeleteFunc(slices.Clone(state.Files), func(path string) bool { return filepath.Ext(path) != ".nix" })
	c.random.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	files = append([]string{filepath.Join(root, "flake.nix")}, files[:min(len(files), requestFiles)]...)
	for _, path := range files {
		content, err := os.ReadFile(path)
		if err != nil || len(content) == 0 || len(content) > requestMaxSize {
			continue
		}
		c.count["files"]++
		source := string(content)
		c.version(first.handler, second.handler, path, source, -1)
		for range 2 {
			broken, at := c.broken(source)
			c.version(first.handler, second.handler, path, broken, at)
		}
	}
}

type corpusServer struct {
	handler *Handler
	close   func()
}

func (c *requestChecker) server(root string) corpusServer {
	handler := newTestHandler()
	handler.own.eager = true
	options, packages := handler.options, handler.packages
	handler.options, handler.packages = c.options, c.packages
	handler.storePath = func(string, string) (string, bool) { return c.nixpkgs, true }
	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, mustJSON(c.T, map[string]any{"rootUri": mustURI(c.T, root)})); err != nil {
		c.Fatal(err)
	}
	c.settle(handler)
	handler.datasetsChanged()
	return corpusServer{handler, func() {
		c.settle(handler)
		handler.options, handler.packages = options, packages
		handler.Close()
	}}
}

// settle waits longer than the function of that name, as a repository can be large.
func (c *requestChecker) settle(handler *Handler) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := handler.WaitIdle(ctx); err != nil {
		c.Fatal(err)
	}
	if err := handler.waitOwnOptions(ctx); err != nil {
		c.Fatal(err)
	}
}

// broken deletes a few characters, a token or the rest of source, and says where.
func (c *requestChecker) broken(source string) (string, int) {
	tokens := syntax.Lex([]byte(source))
	if len(tokens) == 0 {
		return source, 0
	}
	token := tokens[c.random.Intn(len(tokens))]
	switch c.random.Intn(4) {
	case 0:
		return source[:token.Start], token.Start
	case 1:
		return source[:token.Start] + source[token.End:], token.Start
	case 2: // as when someone types this name now
		middle := c.boundary(source, token.Start+c.random.Intn(token.End-token.Start+1))
		return source[:middle] + source[token.End:], middle
	}
	end := c.boundary(source, min(len(source), token.Start+1+c.random.Intn(40)))
	return source[:token.Start] + source[end:], token.Start
}

// boundary moves offset back to the start of a character.
func (c *requestChecker) boundary(source string, offset int) int {
	for offset > 0 && offset < len(source) && source[offset]&0xC0 == 0x80 {
		offset--
	}
	return offset
}

// version checks one text of the file at path. It also asks at offset at, unless that
// is negative.
func (c *requestChecker) version(first, second *Handler, path, source string, at int) {
	uri := mustURI(c.T, path)
	for _, handler := range []*Handler{first, second} {
		openDocument(c.T, handler, uri, source)
		c.settle(handler)
		defer handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, mustJSON(c.T, map[string]any{"textDocument": map[string]any{"uri": uri}}))
	}
	tree, err := syntax.Parse([]byte(source))
	if err != nil {
		c.Errorf("%s: %v", path, err)
		return
	}
	file := &askedFile{requestChecker: c, handler: first, uri: uri, path: path, source: source,
		index: textpos.NewIndex([]byte(source)), parses: !tree.Root().HasError()}
	offsets := []int{}
	if at >= 0 {
		offsets = append(offsets, at)
	}
	tokens := syntax.Lex([]byte(source))
	for range requestPlaces {
		offset := c.random.Intn(len(source) + 1)
		if len(tokens) > 0 && c.random.Intn(5) > 0 {
			token := tokens[c.random.Intn(len(tokens))]
			offset = token.Start + c.random.Intn(token.End-token.Start+1)
		}
		offsets = append(offsets, c.boundary(source, offset))
	}
	for _, offset := range offsets {
		c.count["places"]++
		file.askAll(offset)
	}
	c.random.Shuffle(len(file.asked), func(i, j int) { file.asked[i], file.asked[j] = file.asked[j], file.asked[i] })
	for _, q := range file.asked {
		if answer := c.ask(second, q); answer != q.answer {
			c.Errorf("%s %s: the answer depends on what was asked before:\n%s\n%s", q.method, q.where, short(q.answer), short(answer))
		}
	}
}

func short(text string) string { return text[:min(len(text), 600)] }

// ask returns the answer to q as JSON, or the message of an error that the protocol
// allows.
func (c *requestChecker) ask(handler *Handler, q asked) (answer string) {
	defer func() {
		if r := recover(); r != nil {
			c.Errorf("%s %s: panic: %v\n%s", q.method, q.where, r, debug.Stack())
		}
	}()
	before := processorTime()
	result, err := handler.Handle(context.Background(), q.method, q.params)
	if used := processorTime() - before; used > c.slowest {
		c.slowest, c.slowestAt = used, q.method+" "+q.where
		if used > requestMaxCPU {
			c.Errorf("%s %s: %d ms of processor time", q.method, q.where, used)
		}
	}
	var refused *lsp.ResponseError
	if errors.As(err, &refused) && refused.Code == errRequestFailed {
		return "refused: " + refused.Message
	}
	if err != nil {
		c.Errorf("%s %s: %v", q.method, q.where, err)
	}
	return string(mustJSON(c.T, result))
}

// processorTime returns the milliseconds this process has computed. It is 0 off Linux.
func processorTime() int {
	stat, _ := os.ReadFile("/proc/self/stat")
	_, rest, _ := strings.Cut(string(stat), ") ")
	fields := strings.Fields(rest)
	if len(fields) < 13 {
		return 0
	}
	user, _ := strconv.Atoi(fields[11])
	system, _ := strconv.Atoi(fields[12])
	return (user + system) * 10
}

type askedFile struct {
	*requestChecker
	handler   *Handler
	uri, path string
	source    string
	index     *textpos.Index
	parses    bool
	asked     []asked
}

// request asks for method at offset, checks that it answers and decodes the answer.
// It reports whether there is one.
func (f *askedFile) request(method string, offset int, more map[string]any, into any) (string, bool) {
	pos := f.index.PositionAt(offset)
	params := map[string]any{"textDocument": map[string]any{"uri": f.uri}, "position": pos}
	maps.Copy(params, more)
	broken := ""
	if !f.parses {
		broken = " (broken)"
	}
	from, to := max(0, offset-60), min(len(f.source), offset+40)
	q := asked{method: method, params: mustJSON(f.T, params),
		where: fmt.Sprintf("%s:%d:%d%s %q", f.path, pos.Line+1, pos.Character+1, broken, f.source[from:offset]+"|"+f.source[offset:to])}
	q.answer = f.ask(f.handler, q)
	f.asked = append(f.asked, q)
	if q.answer == "null" || q.answer == "[]" || strings.HasPrefix(q.answer, "refused: ") {
		return q.where, false
	}
	f.count["answers to "+method]++
	fmt.Fprintf(f.samples, "%s\t%s\t%s\n", method, q.where, q.answer)
	if err := json.Unmarshal([]byte(q.answer), into); err != nil {
		f.Errorf("%s %s: %v in %s", method, q.where, err, short(q.answer))
		return q.where, false
	}
	return q.where, true
}

func (f *askedFile) askAll(offset int) {
	pos := toProtocolPosition(f.index.PositionAt(offset))
	here := protocolRange{Start: pos, End: pos}
	fail := func(method, where, format string, args ...any) {
		f.T.Helper()
		f.Errorf("%s %s: %s", method, where, fmt.Sprintf(format, args...))
	}
	covers := func(r protocolRange) bool {
		return f.inside(f.source, r) && !protocolRangeLess(here, protocolRange{r.Start, r.Start}) && !protocolRangeLess(protocolRange{r.End, r.End}, here)
	}

	var hover Hover
	if where, ok := f.request(lsp.MethodTextDocumentHover, offset, nil, &hover); ok {
		if !covers(hover.Range) {
			fail("hover", where, "range %v is not around the cursor", hover.Range)
		}
		if problem := markdownProblem(hover.Contents.Value); problem != "" {
			fail("hover", where, "%s in %q", problem, hover.Contents.Value)
		}
	}

	var raw json.RawMessage
	if where, ok := f.request(lsp.MethodTextDocumentCompletion, offset, nil, &raw); ok {
		var list CompletionList
		if raw[0] == '[' {
			_ = json.Unmarshal(raw, &list.Items)
		} else {
			_ = json.Unmarshal(raw, &list)
		}
		seen := map[string]bool{}
		for i, item := range list.Items {
			if seen[item.Label] {
				fail("completion", where, "%s is there twice", item.Label)
			}
			seen[item.Label] = true
			if item.TextEdit == nil || !covers(item.TextEdit.Range) || item.TextEdit.Range.Start.Line != item.TextEdit.Range.End.Line {
				fail("completion", where, "%s has the edit %+v", item.Label, item.TextEdit)
				continue
			}
			if i%25 != 0 {
				continue
			}
			resolved, err := f.handler.Handle(context.Background(), lsp.MethodCompletionItemResolve, mustJSON(f.T, item))
			if err != nil {
				fail("resolve", where, "%s: %v", item.Label, err)
			} else if doc := resolved.(CompletionItem).Documentation; doc != nil {
				if problem := markdownProblem(doc.Value); problem != "" {
					fail("resolve", where, "%s: %s in %q", item.Label, problem, doc.Value)
				}
			}
		}
	}

	var help SignatureHelp
	if where, ok := f.request(lsp.MethodTextDocumentSignatureHelp, offset, nil, &help); ok {
		for _, s := range help.Signatures {
			units := len(utf16Units(s.Label))
			for _, p := range s.Parameters {
				if p.Label[0] < 0 || p.Label[0] >= p.Label[1] || p.Label[1] > units {
					fail("signatureHelp", where, "parameter %v is outside %q", p.Label, s.Label)
				}
				if p.Documentation != nil {
					if problem := markdownProblem(p.Documentation.Value); problem != "" {
						fail("signatureHelp", where, "%s in %q", problem, p.Documentation.Value)
					}
				}
			}
			if s.Documentation != nil {
				if problem := markdownProblem(s.Documentation.Value); problem != "" {
					fail("signatureHelp", where, "%s in %q", problem, s.Documentation.Value)
				}
			}
		}
	}

	locations := func(method string, more map[string]any) {
		var raw json.RawMessage
		where, ok := f.request(method, offset, more, &raw)
		if !ok {
			return
		}
		var all []Location
		if raw[0] == '[' {
			_ = json.Unmarshal(raw, &all)
		} else {
			all = make([]Location, 1)
			_ = json.Unmarshal(raw, &all[0])
		}
		seen := map[Location]bool{}
		for _, l := range all {
			if seen[l] {
				fail(method, where, "%v is there twice", l)
			}
			seen[l] = true
			if text, ok := f.read(l.URI); !ok || !f.inside(text, l.Range) {
				fail(method, where, "%v is not in the file", l)
			}
		}
	}
	locations(lsp.MethodTextDocumentDefinition, nil)
	locations(lsp.MethodTextDocumentReferences, map[string]any{"context": map[string]any{"includeDeclaration": true}})

	var highlights []DocumentHighlight
	if where, ok := f.request(lsp.MethodTextDocumentDocumentHighlight, offset, nil, &highlights); ok {
		if !slices.ContainsFunc(highlights, func(h DocumentHighlight) bool { return covers(h.Range) }) {
			fail("documentHighlight", where, "%v has not the name at the cursor", highlights)
		}
	}

	diagnostics, _ := shown(f.handler, f.uri)
	diagnostics = slices.DeleteFunc(slices.Clone(diagnostics), func(d protocolDiagnostic) bool {
		return protocolRangeLess(here, protocolRange{d.Range.Start, d.Range.Start}) || protocolRangeLess(protocolRange{d.Range.End, d.Range.End}, here)
	})
	if diagnostics == nil {
		diagnostics = []protocolDiagnostic{}
	}
	var actions []CodeAction
	if where, ok := f.request(lsp.MethodTextDocumentCodeAction, offset, map[string]any{"range": here, "context": map[string]any{"diagnostics": diagnostics}}, &actions); ok {
		for _, action := range actions {
			kind, _, _ := strings.Cut(action.Title, " '")
			f.count["action "+kind]++
			if action.Edit != nil {
				f.checkEdit(where, action.Title, action.Edit)
			}
		}
	}

	var edit WorkspaceEdit
	if where, ok := f.request(lsp.MethodTextDocumentRename, offset, map[string]any{"newName": "renamedName"}, &edit); ok {
		f.checkEdit(where, "rename", &edit)
	}
}

// checkEdit applies an edit and checks that a file that parsed still does.
func (f *askedFile) checkEdit(where, title string, edit *WorkspaceEdit) {
	changes := maps.Clone(edit.Changes)
	if changes == nil {
		changes = map[string][]TextEdit{}
	}
	for _, d := range edit.DocumentChanges {
		changes[d.TextDocument.URI] = append(changes[d.TextDocument.URI], d.Edits...)
	}
	if len(changes) == 0 {
		f.Errorf("%s %s: no edit", title, where)
	}
	for uri, edits := range changes {
		source, ok := f.read(uri)
		if !ok {
			f.Errorf("%s %s: edits %s, which is not there", title, where, uri)
			continue
		}
		slices.SortStableFunc(edits, func(a, b TextEdit) int {
			if protocolRangeLess(a.Range, b.Range) {
				return -1
			}
			return 1
		})
		for i, e := range edits {
			if !f.inside(source, e.Range) {
				f.Errorf("%s %s: edit %v is outside the file", title, where, e)
				return
			}
			if i > 0 && protocolRangeLess(protocolRange{e.Range.Start, e.Range.Start}, protocolRange{edits[i-1].Range.End, edits[i-1].Range.End}) {
				f.Errorf("%s %s: edits overlap: %v %v", title, where, edits[i-1], e)
				return
			}
		}
		result := applyEdits(f.T, source, edits)
		if result == source {
			f.Errorf("%s %s: changes nothing", title, where)
		}
		before, err1 := syntax.Parse([]byte(source))
		after, err2 := syntax.Parse([]byte(result))
		if err1 != nil || err2 != nil || !before.Root().HasError() && after.Root().HasError() {
			f.Errorf("%s %s: does not parse any more: %v", title, where, edits)
		}
	}
}

// read returns the text at uri as the server sees it.
func (f *askedFile) read(uri string) (string, bool) {
	if uri == f.uri {
		return f.source, true
	}
	path, err := vfs.URIToPath(uri)
	if err != nil {
		return "", false
	}
	content, err := os.ReadFile(path)
	return string(content), err == nil
}

// inside reports whether r is a range of source.
func (f *askedFile) inside(source string, r protocolRange) bool {
	index := textpos.NewIndex([]byte(source))
	for _, pos := range []protocolPosition{r.Start, r.End} {
		if toProtocolPosition(index.PositionAt(index.OffsetAt(textpos.Position(pos)))) != pos {
			return false
		}
	}
	return !protocolRangeLess(protocolRange{r.End, r.End}, protocolRange{r.Start, r.Start})
}

func utf16Units(text string) []uint16 {
	var units []uint16
	for _, r := range text {
		units = append(units, 0)
		if r > 0xFFFF {
			units = append(units, 0)
		}
	}
	return units
}

// markdownProblem says what is wrong with a text that an editor renders, or "".
func markdownProblem(text string) string {
	if strings.TrimSpace(text) == "" {
		return "nothing"
	}
	fence := ""
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		ticks := trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, "`"))]
		if len(ticks) < 3 || len(line)-len(trimmed) > 3 {
			continue
		}
		rest := strings.TrimSpace(trimmed[len(ticks):])
		switch {
		case fence == "" && !strings.Contains(rest, "`"):
			fence = ticks
		case fence != "" && len(ticks) >= len(fence) && rest == "":
			fence = ""
		case fence != "" && len(ticks) >= len(fence):
			return "a fence in a fence"
		}
	}
	if fence != "" {
		return "a fence that does not end"
	}
	return ""
}
