package nixpkgs

import (
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func corpus(t *testing.T) (dir string, s *Source) {
	t.Helper()
	dir = os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	return dir, open(t, filepath.Join(dir, "repos", "NixOS__nixpkgs"))
}

func dataset[T any](t *testing.T, dir, name string, parse func(io.Reader) (T, error)) T {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "data", name))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the corpus has no " + name)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := parse(brotli.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCorpusScanMatchesParse compares the token scan with a full syntax tree on
// the real package lists: the same entries, name ranges and called paths.
func TestCorpusScanMatchesParse(t *testing.T) {
	_, s := corpus(t)
	lists := []string{allPackages, topLevel + "aliases.nix", libDefault, "maintainers/maintainer-list.nix"}
	for _, set := range packageSets {
		lists = append(lists, set.files...)
	}
	for _, list := range lists {
		t.Run(filepath.Base(list), func(t *testing.T) {
			t.Parallel()
			_, src, ok := s.read(list)
			if !ok {
				t.Skip("not in this nixpkgs")
			}
			tree, err := syntax.Parse(src)
			if err != nil {
				t.Fatal(err)
			}
			var want []syntax.Node
			tree.Walk(func(n syntax.Node) bool {
				if n.Kind() == "binding_set" && strings.HasSuffix(n.Parent().Kind(), "attrset_expression") {
					if entries := n.NamedChildren(); len(entries) > len(want) {
						want = entries
					}
				}
				return true
			})
			entries := mainSet(src)
			if len(entries) != len(want) {
				t.Fatalf("%d entries, the tree has %d", len(entries), len(want))
			}
			index := map[string]bool{}
			names := 0
			for i, node := range want {
				attrs := node.ChildByFieldName("attrs").NamedChildren()
				binding := node.Kind() == "binding"
				if binding {
					attrs = node.ChildByFieldName("attrpath").NamedChildren()[:1]
				}
				for _, attr := range attrs {
					name, ok := syntax.StaticName(attr)
					if !ok || index[name] {
						continue
					}
					index[name] = true
					names++
					at, ok := entries[i].defines(src, name)
					if !ok || at != (span{attr.StartByte(), attr.EndByte()}) {
						t.Errorf("%s is at %v, the tree has %d", name, at, attr.StartByte())
					}
					// An earlier entry must not claim the name.
					if names%7 == 0 {
						if _, first, _ := find(src, entries, name); first != at {
							t.Errorf("%s is found at %v first, not at %v", name, first, at)
						}
					}
				}
				if binding && len(node.ChildByFieldName("attrpath").NamedChildren()) == 1 {
					value := node.ChildByFieldName("expression")
					if got, want := called(entries[i].value(src)).Text(), called(value).Text(); got != want {
						t.Errorf("entry %d calls %q, the tree has %q", i, got, want)
					}
				}
			}
			t.Logf("%d names in %d entries agree", names, len(want))
		})
	}
}

func TestCorpusPackages(t *testing.T) {
	t.Parallel()
	dir, s := corpus(t)
	index := dataset(t, dir, "nixos-unstable-packages.json.br", packages.ParseStream)
	random := rand.New(rand.NewPCG(1, 2))
	var top, all [][]string
	sets := map[string][][]string{}
	children, _ := index.Children(nil, "", index.Len())
	for _, c := range children {
		members, _ := index.Children([]string{c.Name}, "", index.Len())
		if len(members) == 0 {
			top = append(top, []string{c.Name})
		}
		for _, m := range members {
			sets[c.Name] = append(sets[c.Name], []string{c.Name, m.Name})
		}
		all = append(all, sets[c.Name]...)
	}
	all = append(all, top...)
	sample := func(paths [][]string, n int) [][]string {
		paths = slices.Clone(paths)
		random.Shuffle(len(paths), func(i, j int) { paths[i], paths[j] = paths[j], paths[i] })
		return paths[:min(n, len(paths))]
	}
	resolve := func(paths [][]string) (found int, files int, missed []string) {
		for _, path := range paths {
			_, r, ok := s.Package(path)
			switch {
			case !ok:
				missed = append(missed, strings.Join(path, "."))
			case r == (syntax.Range{}):
				files++
				fallthrough
			default:
				found++
			}
		}
		return found, files, missed
	}

	picked := sample(top, 1000)
	found, files, missed := resolve(picked)
	t.Logf("top level: %d of %d resolve, %d to a file; missed %q", found, len(picked), files, missed)
	if found < len(picked)*95/100 {
		t.Error("too few top-level names resolve")
	}
	mixed := sample(all, 1000)
	found, files, _ = resolve(mixed)
	t.Logf("every set: %d of %d resolve, %d to a file", found, len(mixed), files)

	var names []string
	for name, members := range sets {
		if len(members) >= 40 {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return len(sets[b]) - len(sets[a]) })
	for _, name := range names {
		found, files, missed := resolve(sample(sets[name], 10))
		t.Logf("%-32s %5d names: %2d of %2d, %2d to a file; missed %.90q", name, len(sets[name]), found, found+len(missed), files, strings.Join(missed[:min(3, len(missed))], " "))
	}
	for i, path := range slices.Concat(picked[:35], sample(sets["python313Packages"], 8), sample(sets["perlPackages"], 4), sample(sets["linuxPackages"], 3)) {
		file, r, ok := s.Package(path)
		t.Logf("check %2d %-40s %s", i+1, strings.Join(path, "."), show(t, s, file, r, ok))
	}
}

func TestCorpusLibrary(t *testing.T) {
	t.Parallel()
	_, s := corpus(t)
	_, src, _ := s.read(libDefault)
	total, inherits := 0, []string{}
	for _, e := range mainSet(src) {
		names := e
		if e.isInherit(src) {
			names = e[1+len(e.source(src)):]
		}
		for len(names) > 0 {
			name, n := attrName(src, names)
			total++
			file, _, ok := s.Library([]string{name})
			if !ok {
				t.Errorf("lib.%s does not resolve", name)
			}
			fromSelf := e.isInherit(src) && strings.Contains(e.value(src).Text(), "self")
			if fromSelf && strings.HasSuffix(file, libDefault) {
				inherits = append(inherits, name)
			}
			if !e.isInherit(src) {
				break
			}
			names = names[n:]
		}
	}
	t.Logf("%d names, %d stop at the inherit in lib/default.nix: %q", total, len(inherits), inherits)
	for _, attr := range []string{"mkIf", "types.str", "types.submodule", "strings.concatMapStrings", "concatMapStrings", "id", "licenses.mit", "maintainers.dmjio", "systems.examples.riscv64", "platforms.linux", "length", "mkOption", "getExe", "genAttrs", "cleanSource", "fileset.toSource", "generators.toINI", "versionOlder", "optionalString", "teams.nix", "systems.elaborate", "network.ipv6.fromString"} {
		file, r, ok := s.Library(strings.Split(attr, "."))
		t.Logf("check lib.%-28s %s", attr, show(t, s, file, r, ok))
	}
}

func TestCorpusOptions(t *testing.T) {
	t.Parallel()
	dir, s := corpus(t)
	index := dataset(t, dir, "nixos-unstable-options.json.br", options.Parse)
	var docs []*options.Doc
	var walk func(path []string)
	walk = func(path []string) {
		for _, c := range index.Children(path) {
			child := append(slices.Clip(path), c.Name)
			if doc, ok := index.Lookup(child); ok {
				docs = append(docs, doc)
			}
			if c.HasChildren {
				walk(child)
				walk(append(slices.Clip(child), "any"))
			}
		}
	}
	walk(nil)
	random := rand.New(rand.NewPCG(1, 2))
	random.Shuffle(len(docs), func(i, j int) { docs[i], docs[j] = docs[j], docs[i] })
	exact, files := 0, 0
	var missed []string
	docs = docs[:min(1000, len(docs))]
	for i, doc := range docs {
		file, r, ok := s.Option(doc.Loc, doc.Declarations)
		switch {
		case !ok:
			missed = append(missed, strings.Join(doc.Loc, "."))
		case r == (syntax.Range{}):
			files++
		default:
			exact++
		}
		if i < 40 {
			t.Logf("check %-60s %s", strings.Join(doc.Loc, "."), show(t, s, file, r, ok))
		}
	}
	t.Logf("%d options: %d to the binding, %d to the file; %d missed %.300q", len(docs), exact, files, len(missed), missed)
	if exact < len(docs)*3/4 {
		t.Error("too few options lead to their binding")
	}
}

func TestCorpusCost(t *testing.T) {
	_, s := corpus(t)
	for _, tc := range []struct {
		what  string
		limit time.Duration
		ask   func()
	}{
		{"by-name", 5 * time.Millisecond, func() { s.Package([]string{"hello"}) }},
		{"all-packages", 50 * time.Millisecond, func() { s.Package([]string{"python3Packages"}) }},
		{"alias", 50 * time.Millisecond, func() { s.Package([]string{"zyn-fusion"}) }},
		{"missing", 50 * time.Millisecond, func() { s.Package([]string{"no-such-name"}) }},
		{"python3Packages", 0, func() { s.Package([]string{"python3Packages", "requests"}) }},
		{"perlPackages", 0, func() { s.Package([]string{"perlPackages", "YAML"}) }},
		{"lib.mkIf", 0, func() { s.Library([]string{"mkIf"}) }},
		{"lib.concatMapStrings", 0, func() { s.Library([]string{"concatMapStrings"}) }},
		{"option", 0, func() {
			s.Option([]string{"services", "nginx", "enable"}, []string{"nixos/modules/services/web-servers/nginx/default.nix"})
		}},
	} {
		tc.ask()
		times := make([]time.Duration, 15)
		for i := range times {
			start := time.Now()
			tc.ask()
			times[i] = time.Since(start)
		}
		slices.Sort(times)
		t.Logf("%-22s median %v, worst %v", tc.what, times[7], times[14])
		if tc.limit > 0 && times[7] > tc.limit {
			t.Errorf("%s takes %v, want under %v", tc.what, times[7], tc.limit)
		}
	}
	kept := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := kept()
	for range 20 {
		for _, name := range []string{"hello", "python3Packages", "no-such-name"} {
			s.Package([]string{name})
		}
		s.Package([]string{"perlPackages", "YAML"})
		s.Library([]string{"mkIf"})
	}
	grown := kept() - before
	runtime.KeepAlive(s)
	t.Logf("heap kept after 100 questions: %d bytes", grown)
	if grown > 2<<20 {
		t.Error("answers keep memory")
	}
}
