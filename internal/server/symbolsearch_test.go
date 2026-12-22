package server

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

// plainSymbol is a symbol with its name in lower case.
type plainSymbol struct {
	lower string
	SymbolInformation
}

// plainSymbols parses every file and returns all symbols, in the order of the
// files and then of their ranges.
func plainSymbols(t *testing.T, h *Handler) []plainSymbol {
	t.Helper()
	snap := h.snapshot(context.Background())
	found := make([][]plainSymbol, len(snap.Disk.Files))
	err := parallel(context.Background(), len(found), func(i int) error {
		path := snap.Disk.Files[i]
		file := snap.file(path)
		if file == nil {
			return nil
		}
		bindings, err := file.Scopes(context.Background())
		if err != nil {
			return err
		}
		uri := address(snap, path).URI
		for _, b := range bindings.Bindings {
			kind := symbolKindField
			switch b.Kind {
			case scopes.LetBinding:
				kind = symbolKindVariable
			case scopes.RecAttr, scopes.AttrBinding:
			default:
				continue
			}
			if name := strings.Clone(b.AttrPath); !b.Dynamic && name != "" {
				found[i] = append(found[i], plainSymbol{strings.ToLower(name),
					SymbolInformation{Name: name, Kind: kind, Location: Location{URI: uri, Range: toProtocolRange(b.NameRange)}}})
			}
		}
		slices.SortStableFunc(found[i], func(a, b plainSymbol) int {
			if protocolRangeLess(a.Location.Range, b.Location.Range) {
				return -1
			} else if protocolRangeLess(b.Location.Range, a.Location.Range) {
				return 1
			}
			return 0
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return slices.Concat(found...)
}

// plainAnswer looks at every symbol for a query.
func plainAnswer(all []plainSymbol, query string) []SymbolInformation {
	query = strings.ToLower(query)
	ranked := make([][]SymbolInformation, 3)
	for _, symbol := range all {
		switch {
		case symbol.lower == query || query == "":
			ranked[0] = append(ranked[0], symbol.SymbolInformation)
		case strings.HasPrefix(symbol.lower, query):
			ranked[1] = append(ranked[1], symbol.SymbolInformation)
		case strings.Contains(symbol.lower, query):
			ranked[2] = append(ranked[2], symbol.SymbolInformation)
		}
	}
	answer := slices.Concat(ranked...)
	return answer[:min(len(answer), workspaceSymbolCap)]
}

func checkSearch(t *testing.T, h *Handler, query string) {
	t.Helper()
	disk := h.snapshot(context.Background()).Disk
	got, want := requestWorkspaceSymbols(t, h, query), plainAnswer(plainSymbols(t, h), query)
	if h.snapshot(context.Background()).Disk != disk {
		checkSearch(t, h, query) // the server noticed a change in between
		return
	}
	compareSymbols(t, query, got, want)
}

func compareSymbols(t *testing.T, query string, got, want []SymbolInformation) {
	t.Helper()
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) || got[i] != want[i] {
			t.Fatalf("query %q: %d symbols, want %d; they differ from number %d:\n got %+v\nwant %+v",
				query, len(got), len(want), i, got[min(i, len(got)):min(i+1, len(got))], want[min(i, len(want)):min(i+1, len(want))])
		}
	}
}

// NIXLS_CORPUS names a directory of Nix files, such as a clone of nixpkgs. The
// search agrees with parsing all of it.
func TestSymbolSearchOnCorpus(t *testing.T) {
	root := os.Getenv("NIXLS_CORPUS")
	if root == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	h := newTestHandler()
	// initWorkspace would give up after ten seconds.
	if _, err := h.Handle(context.Background(), "initialize", mustJSON(t, map[string]any{"rootUri": mustURI(t, root)})); err != nil {
		t.Fatal(err)
	}
	if err := h.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := plainSymbols(t, h)
	r := rand.New(rand.NewPCG(1, 1))
	for i := range 200 {
		name := []rune(all[r.IntN(len(all))].Name)
		from := r.IntN(len(name))
		query := string(name[from : from+1+r.IntN(min(12, len(name)-from))])
		switch i % 4 {
		case 0:
			query = strings.ToUpper(query)
		case 1:
			query += "x"
		}
		compareSymbols(t, query, requestWorkspaceSymbols(t, h, query), plainAnswer(all, query))
	}
	t.Logf("200 queries over %d symbols", len(all))
}

var searchNames = []string{
	"zlib", "zlibNG", "ZLIB", "libz", "version", "Version", "pname", "meta", "meta.license", "src", "enable", "a", "ab", "abc", "xabc",
	`"zlib"`, `"q r"`, `"é"`, `"École"`, `"ÉCOLE.x"`, `"İx"`, `a."b c"`, "a . b", `"a\"b"`, `${"zlib"}`, `${zlib}`, `"z${lib}"`, `""`, `"$$"`, `"日本"`,
}

// randomSource returns a file with some of the names. One in eight is broken.
func randomSource(r *rand.Rand) string {
	var body func(depth int) string
	body = func(depth int) string {
		var b strings.Builder
		for range r.IntN(4) {
			name := searchNames[r.IntN(len(searchNames))]
			value := "1"
			if depth < 3 {
				switch r.IntN(6) {
				case 0:
					value = "{ " + body(depth+1) + "}"
				case 1:
					value = "rec { " + body(depth+1) + "}"
				case 2:
					value = "let " + body(depth+1) + "in x: with x; { zlib ? 1, src }: { " + body(depth+1) + "}"
				case 3:
					value = "\"t ${ { " + body(depth+1) + "} }\""
				}
			}
			if r.IntN(4) == 0 && !strings.Contains(name, ".") && !strings.Contains(name, " . ") {
				fmt.Fprintf(&b, "inherit %s %s; ", []string{"", "(x)"}[r.IntN(2)], name)
			} else {
				fmt.Fprintf(&b, "%s = %s;%s", name, value, []string{" ", "\n", " # zlib\n"}[r.IntN(3)])
			}
		}
		return b.String()
	}
	src := "{ " + body(0) + "}"
	if r.IntN(8) == 0 {
		src = src[:r.IntN(len(src))]
	}
	return src
}

func randomQuery(r *rand.Rand) string {
	fixed := []string{"", "zlib", "lib", "ZL", "a\"b", "é", "école", "a.b", "a . b", ".", "$", "version", "vers", "nothing", "\"", "i̇x", "本"}
	if r.IntN(2) == 0 {
		return fixed[r.IntN(len(fixed))]
	}
	name := []rune(searchNames[r.IntN(len(searchNames))])
	from := r.IntN(len(name))
	return string(name[from : from+1+r.IntN(len(name)-from)])
}

// The search agrees with parsing everything, whatever the editor and other
// programs do to the files, and whether or not the server has heard of it.
func TestSymbolSearchMatchesPlainMethod(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 1))
			root := t.TempDir()
			path := func() string {
				return filepath.Join(root, fmt.Sprintf("d%d", r.IntN(3)), fmt.Sprintf("f%d.nix", r.IntN(12)))
			}
			old := time.Now().Add(-time.Hour)
			write := func(path string) {
				writeFile(t, path, randomSource(r))
				if r.IntN(4) > 0 { // otherwise it is too new to be sure of
					old = old.Add(time.Second)
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			writeFile(t, filepath.Join(root, "flake.nix"), "{ zlib = 1; }")
			for range 25 {
				write(path())
			}
			h := newTestHandler()
			initWorkspace(t, h, root)
			settle(t, h)
			open := map[string]int{}
			for range 60 {
				switch p := path(); r.IntN(6) {
				case 0, 1:
					write(p)
					if r.IntN(2) == 0 {
						sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, p), "type": 2}})
					}
				case 2:
					_ = os.Remove(p)
					if r.IntN(2) == 0 {
						sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, p), "type": 2}})
					}
				case 3:
					if open[p]++; open[p] == 1 {
						openDocument(t, h, mustURI(t, p), randomSource(r))
					} else {
						changeText(t, h, mustURI(t, p), open[p], whole(randomSource(r)))
					}
				case 4:
					if open[p] > 0 {
						send(t, h, lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, p)}})
						delete(open, p)
					}
				case 5:
					settle(t, h)
				}
				checkSearch(t, h, randomQuery(r))
			}
			settle(t, h)
			for range 40 {
				checkSearch(t, h, randomQuery(r))
			}
		})
	}
}

// A search that stops early must give the first symbols of the whole order.
func TestSymbolSearchStopsAtTheCap(t *testing.T) {
	root := t.TempDir()
	for i := range 400 {
		src := fmt.Sprintf("{ xneedle%d = 1; }", i)
		if i%5 == 0 {
			src = fmt.Sprintf("{ needle%d = 1; }", i)
		}
		if i > 380 {
			src = "{ b = { needle = 1; }; Needle = 2; }"
		}
		writeFile(t, filepath.Join(root, fmt.Sprintf("f%03d.nix", i)), src)
	}
	writeFile(t, filepath.Join(root, "flake.nix"), "{ }")
	h := newTestHandler()
	initWorkspace(t, h, root)
	settle(t, h)
	for _, query := range []string{"needle", "needl", "eedle", "needle1", "", "n"} {
		checkSearch(t, h, query)
	}
	if first := requestWorkspaceSymbols(t, h, "needle")[0].Name; first != "needle" {
		t.Errorf("the first symbol is %q, want the exact match", first)
	}
}

// Names with escapes are found by their value.
func TestSymbolSearchFindsEscapedNames(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), `{ inherit (x) "a\"b" "c\\d"; }`)
	h := newTestHandler()
	initWorkspace(t, h, root)
	settle(t, h)
	for _, query := range []string{`a"b`, `c\d`} {
		if found := requestWorkspaceSymbols(t, h, query); len(found) != 1 || found[0].Name != query {
			t.Errorf("query %s finds %v", query, found)
		}
	}
}

func TestSymbolSearchStopsWhenCancelled(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	var files []string
	for i := range 6 {
		src := "{\n" + strings.Repeat("  needle = { a = [ 1 2 3 ]; b = \"x\"; };\n", 14000) + "}\n"
		files = append(files, filepath.Join(root, fmt.Sprintf("f%d.nix", i)))
		writeFile(t, files[i], src)
		if err := os.Chtimes(files[i], old, old); err != nil {
			t.Fatal(err)
		}
	}
	snap := &Snapshot{Disk: &project.State{Files: files}}
	var signatures symbolSearch
	search := func(ctx context.Context, signed bool) error {
		kept := &symbolSearch{} // a search that did not stop has signed the files
		if signed {
			kept = &signatures
			kept.large = nil
		}
		s := nameSearch{snap: snap, kept: kept, query: symbols.NewQuery("needle"), files: files}
		return s.run(ctx)
	}
	if err := search(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	for _, signed := range []bool{false, true} {
		for _, after := range []time.Duration{0, 5 * time.Millisecond, 20 * time.Millisecond} {
			// A busy machine slows some tries, a search that does not stop all of them.
			var took time.Duration
			for range 5 {
				ctx, cancel := context.WithCancel(context.Background())
				cancelled := make(chan time.Time, 1)
				time.AfterFunc(after, func() { cancelled <- time.Now(); cancel() })
				err := search(ctx, signed)
				took = time.Since(<-cancelled)
				if !signed && err != context.Canceled {
					t.Errorf("a search cancelled after %s returned %v", after, err)
				}
				if took <= 100*time.Millisecond {
					break
				}
			}
			if took <= 100*time.Millisecond {
				continue
			}
			// All tries were slow, so compare with a whole search of the same kind on
			// this machine now.
			start := time.Now()
			if err := search(context.Background(), signed); err != nil {
				t.Fatal(err)
			}
			if all := time.Since(start); took > all/8 {
				t.Errorf("signed %v: a search cancelled after %s went on for %s, five times, and a whole one takes %s", signed, after, took, all)
			}
		}
	}
}
