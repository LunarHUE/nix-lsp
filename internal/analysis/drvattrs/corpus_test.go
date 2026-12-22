package drvattrs

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/attrset"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const nixpkgsDir = "NixOS__nixpkgs"

func corpusRepos(t *testing.T) string {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	return filepath.Join(dir, "repos")
}

var identifiers = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_-]*`)

// addWords adds every identifier in the files below root that match keep.
func addWords(t *testing.T, words map[string]bool, root string, keep func(path string) bool) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !keep(path) {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		for _, word := range identifiers.FindAllString(string(src), -1) {
			words[strings.TrimRight(word, "-")] = true // "${name-}" in a hook
		}
		return err
	})
	if err != nil || files == 0 {
		t.Fatalf("%s: %d files, %v", root, files, err)
	}
}

func hasSuffix(suffixes ...string) func(string) bool {
	return func(path string) bool {
		return slices.ContainsFunc(suffixes, func(s string) bool { return strings.HasSuffix(path, s) })
	}
}

// TestTableInNixpkgs looks for every name in the tables in the code that defines
// the builders, their setup hooks and the manual. The packages that merely use the
// builders do not count.
func TestTableInNixpkgs(t *testing.T) {
	nixpkgs := filepath.Join(corpusRepos(t), nixpkgsDir)
	shared := map[string]bool{}
	source := hasSuffix(".nix", ".sh", ".bash", ".py")
	addWords(t, shared, filepath.Join(nixpkgs, "pkgs/stdenv/generic"), source)
	addWords(t, shared, filepath.Join(nixpkgs, "pkgs/build-support"), source)
	addWords(t, shared, filepath.Join(nixpkgs, "doc"), hasSuffix(".md"))
	addWords(t, shared, filepath.Join(nixpkgs, "pkgs/development/interpreters/python"), source)
	addWords(t, shared, filepath.Join(nixpkgs, "pkgs/development/libraries/qt-5/hooks"), source)
	addWords(t, shared, filepath.Join(nixpkgs, "pkgs/by-name"), hasSuffix(".sh"))
	for _, table := range [][]Attr{
		derivationAttrs, phaseAttrs, metaAttrs, passthruAttrs, envAttrs, goEnvAttrs, goAttrs, rustAttrs,
		cargoLockAttrs, npmAttrs, pythonAttrs, shellAttrs, shellApplicationAttrs, runCommandWithAttrs,
		hashAttrs, nameAttrs, fetchAttrs, urlAttrs, curlAttrs, fetchurlAttrs, fetchzipAttrs, refAttrs,
		gitAttrs, fetchgitAttrs, forgeAttrs, githubAttrs, giteaAttrs, gitlabAttrs, sourcehutAttrs,
		pypiAttrs, crateAttrs, fetchpatchAttrs, svnAttrs, hgAttrs,
	} {
		for _, attr := range table {
			if !shared[attr.Name] {
				t.Errorf("%s is not in the nixpkgs source", attr.Name)
			}
		}
	}

	// Attributes of one builder have to be in that builder's own files.
	for _, own := range []struct {
		table []Attr
		dirs  []string
	}{
		{metaAttrs, []string{"pkgs/stdenv/generic/check-meta.nix", "doc/stdenv/meta.chapter.md", "lib/meta.nix"}},
		{goAttrs, []string{"pkgs/build-support/go"}},
		{rustAttrs, []string{"pkgs/build-support/rust"}},
		{cargoLockAttrs, []string{"pkgs/build-support/rust/import-cargo-lock.nix"}},
		{npmAttrs, []string{"pkgs/build-support/node/build-npm-package"}},
		{pythonAttrs, []string{"pkgs/development/interpreters/python"}},
		{shellAttrs, []string{"pkgs/build-support/mkshell"}},
		{append(slices.Clone(shellApplicationAttrs), runCommandWithAttrs...), []string{"pkgs/build-support/trivial-builders"}},
		{slices.Concat(urlAttrs, hashAttrs[1:], nameAttrs, fetchAttrs, curlAttrs, fetchurlAttrs), []string{"pkgs/build-support/fetchurl"}},
		{fetchzipAttrs, []string{"pkgs/build-support/fetchzip"}},
		{slices.Concat(refAttrs, gitAttrs, fetchgitAttrs), []string{"pkgs/build-support/fetchgit"}},
		{slices.Concat(forgeAttrs, refAttrs, githubAttrs), []string{"pkgs/build-support/fetchgithub"}},
		{slices.Concat(forgeAttrs, refAttrs, gitlabAttrs), []string{"pkgs/build-support/fetchgitlab"}},
		{slices.Concat(forgeAttrs, sourcehutAttrs), []string{"pkgs/build-support/fetchsourcehut"}},
		{giteaAttrs, []string{"pkgs/build-support/fetchgitea"}},
		{pypiAttrs, []string{"pkgs/build-support/fetchpypi"}},
		{crateAttrs, []string{"pkgs/build-support/rust/fetchcrate.nix"}},
		{fetchpatchAttrs, []string{"pkgs/build-support/fetchpatch"}},
		{slices.Concat(svnAttrs, hashAttrs, nameAttrs), []string{"pkgs/build-support/fetchsvn"}},
		{slices.Concat(hgAttrs, hashAttrs, nameAttrs), []string{"pkgs/build-support/fetchhg"}},
	} {
		words := map[string]bool{}
		for _, dir := range own.dirs {
			addWords(t, words, filepath.Join(nixpkgs, dir), func(string) bool { return true })
		}
		for _, attr := range own.table {
			if !words[attr.Name] {
				t.Errorf("%s is not in %v", attr.Name, own.dirs)
			}
		}
	}

	names := map[string]bool{}
	addWords(t, names, filepath.Join(nixpkgs, "lib/licenses/licenses.nix"), func(string) bool { return true })
	for name := range strings.Lines(licenses) {
		if name = strings.TrimSpace(name); !names[name] {
			t.Errorf("license %s is not in the nixpkgs source", name)
		}
	}
}

// tally counts the calls in one part of the corpus.
type tally struct {
	files int
	calls map[string]int            // by builder
	seen  map[string]int            // by builder and path, as in "mkDerivation meta.license"
	alike map[string]map[string]int // the functions that end like a builder but were not recognised
}

// TestCorpus logs how many calls are recognised, and which names they often set
// that the tables lack. It fails when At and the count disagree on a call.
func TestCorpus(t *testing.T) {
	repos := corpusRepos(t)
	t.Run("others", func(t *testing.T) {
		runCorpus(t, repos, func(path string) bool { return path == filepath.Join(repos, nixpkgsDir) })
	})
	t.Run("by-name", func(t *testing.T) {
		runCorpus(t, filepath.Join(repos, nixpkgsDir, "pkgs/by-name"), func(string) bool { return false })
	})
}

func runCorpus(t *testing.T, root string, skip func(string) bool) {
	paths := make(chan string)
	total := tally{calls: map[string]int{}, seen: map[string]int{}, alike: map[string]map[string]int{}}
	var lock sync.Mutex
	var wait sync.WaitGroup
	for range 3 {
		wait.Go(func() {
			for path := range paths {
				src, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				tree, err := syntax.Parse(src)
				if err != nil {
					continue
				}
				file := scopes.Analyze(tree)
				f := finder{tree, file}
				tree.Walk(func(n syntax.Node) bool {
					if !isSet(n) {
						return true
					}
					value, parent, functions := outer(n)
					function, argument, ok := syntax.Application(parent)
					if !ok || argument != value {
						return true
					}
					builder := f.builder(function, n, functions)
					lock.Lock()
					defer lock.Unlock()
					if builder == "" {
						if inner, _, ok := syntax.Application(function); ok {
							function = inner
						}
						if name := canonical(lastName(function)); name != "" {
							if total.alike[name] == nil {
								total.alike[name] = map[string]int{}
							}
							total.alike[name][strings.TrimPrefix(path, root)+" "+function.Text()]++
						}
						return true
					}
					total.calls[builder]++
					call, ok := At(tree, file, tree.PositionAt(n.EndByte()-1))
					if (!ok || call.Builder != builder) && len(n.Entries()) == 0 {
						t.Errorf("%s: At gives %v %v for a call of %s", path, call, ok, builder)
					}
					count(&total, builder, nil, attrset.Of(n))
					return true
				})
				lock.Lock()
				total.files++
				lock.Unlock()
			}
		})
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && skip(path) {
			return filepath.SkipDir
		}
		if err == nil && d.Type().IsRegular() && strings.HasSuffix(path, ".nix") {
			paths <- path
		}
		return err
	})
	close(paths)
	wait.Wait()
	if err != nil {
		t.Fatal(err)
	}

	calls := 0
	for _, n := range total.calls {
		calls += n
	}
	t.Logf("%d files, %d calls: %s", total.files, calls, top(total.calls, 1))
	missing := map[string]int{}
	names, known := 0, 0
	for key, n := range total.seen {
		builder, path, _ := strings.Cut(key, " ")
		names += n
		if _, ok := lookup(builder, strings.Split(path, ".")); ok {
			known += n
		} else {
			missing[key] = n
		}
	}
	t.Logf("%d of %d names are in the tables; often missing: %s", known, names, top(missing, 50))
	missingNames := map[string]int{}
	for key, n := range missing {
		_, path, _ := strings.Cut(key, " ")
		missingNames[path] += n
	}
	t.Logf("missing over all builders: %s", top(missingNames, 50))
	for name, functions := range total.alike {
		t.Logf("%s not recognised in %d places, such as %s", name, len(functions), slices.Sorted(maps.Keys(functions))[0])
	}
}

// count adds the names in set, and in the nested sets that have a table.
func count(total *tally, builder string, path []string, set *attrset.Set) {
	for _, attr := range set.Attrs {
		below := append(slices.Clip(path), attr.Name)
		total.seen[builder+" "+strings.Join(below, ".")]++
		if attr.Set != nil && attr.Name != "env" && attr.Name != "passthru" && tablesAt(builder, below) != nil {
			count(total, builder, below, attr.Set)
		}
	}
}

// top lists the counts of at least least, the highest first.
func top(counts map[string]int, least int) string {
	var b strings.Builder
	for _, key := range slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		return cmp.Or(counts[b]-counts[a], cmp.Compare(a, b))
	}) {
		if counts[key] >= least {
			fmt.Fprintf(&b, "%s %d, ", key, counts[key])
		}
	}
	return strings.TrimSuffix(b.String(), ", ")
}
