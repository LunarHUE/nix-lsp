package datadiag

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/andybalholm/brotli"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// oneLetterTypo returns name with one letter dropped, doubled, changed or swapped
// with the next one.
func oneLetterTypo(rng *rand.Rand, name string) string {
	for {
		i := rng.Intn(len(name))
		typo := name
		switch rng.Intn(4) {
		case 0:
			typo = name[:i] + name[i+1:]
		case 1:
			typo = name[:i+1] + name[i:]
		case 2:
			typo = name[:i] + string(rune('a'+rng.Intn(26))) + name[i+1:]
		case 3:
			if i+1 < len(name) {
				typo = name[:i] + name[i+1:i+2] + name[i:i+1] + name[i+2:]
			}
		}
		if typo != name && plainName.MatchString(typo) {
			return typo
		}
	}
}

// oneOf returns one element of list, or none of an empty list.
func oneOf[T any](rng *rand.Rand, list []T) []T {
	if len(list) == 0 {
		return nil
	}
	i := rng.Intn(len(list))
	return list[i : i+1]
}

var plainName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]*$`)

func TestPlantedTypos(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	index := loadOptionsIndex(t)
	for _, path := range []string{
		"networking.firewall.enable", "networking.firewall.allowedTCPPorts",
		"services.openssh.settings.PermitRootLogin", "environment.systemPackages",
	} {
		segs := strings.Split(path, ".")
		for range 40 {
			typo := slices.Clone(segs)
			at := 1 + rng.Intn(len(segs)-1)
			typo[at] = oneLetterTypo(rng, segs[at])
			src := "{ config, x, ... }: { " + strings.Join(typo, ".") + " = x; }"
			got := OptionDiagnostics(mustParse(t, src), index)
			if len(got) != 1 || !slices.Contains(got[0].Suggestions, segs[at]) {
				t.Errorf("%s: got %+v, want a correction to %s", src, got, segs[at])
			}
		}
	}
}

// corpusOptions reads the unstable options file of the corpus.
func corpusOptions(t *testing.T) (dir string, index *options.Index) {
	t.Helper()
	dir = os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	f, err := os.Open(filepath.Join(dir, "data", "nixos-unstable-options.json.br"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the corpus has no options data")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	index, err = options.Parse(brotli.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	return dir, index
}

// eachNixFile calls visit for every Nix file below root.
func eachNixFile(t *testing.T, root string, visit func(path string, src []byte)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
			return err
		}
		src, err := os.ReadFile(path)
		if err == nil {
			visit(path, src)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

var (
	renamedOption = regexp.MustCompile(`mk(?:Renamed|Removed|Alias|Merged|Changed)\w*OptionModule\w*\s*(?:\(\s*)?\[([^\]]*)\]`)
	quotedName    = regexp.MustCompile(`"([^"]*)"`)
)

// TestCorpusOtherOptions checks that options.txt holds every path its header
// promises, and prints the ones to add.
func TestCorpusOtherOptions(t *testing.T) {
	t.Parallel()
	dir, index := corpusOptions(t)
	root, _ := index.Root()
	var mu sync.Mutex
	want := map[string]bool{}
	add := func(path []string) {
		mu.Lock()
		defer mu.Unlock()
		want[strings.Join(path, ".")] = true
	}
	nearMiss := func(path []string) {
		if _, at, names := misspelling(root, path); len(names) > 0 {
			add(path[:at+1])
		}
	}
	eachDeclared := func(root string, visit func(path []string)) {
		eachNixFile(t, root, func(_ string, src []byte) {
			if !bytes.Contains(src, []byte("options")) {
				return
			}
			tree, err := syntax.Parse(src)
			if err != nil {
				return
			}
			for path := range declaredOptions(tree) {
				visit(strings.Split(path, "."))
			}
		})
	}
	repos := filepath.Join(dir, "repos")
	var wg sync.WaitGroup
	for _, other := range []string{"nix-community__home-manager/modules", "nix-darwin__nix-darwin/modules", "cachix__devenv/src/modules"} {
		wg.Go(func() {
			eachDeclared(filepath.Join(repos, other), func(path []string) {
				nearMiss(path)
				if len(path) < 2 {
					return
				}
				if group, ok := root.Child(path[0]); ok {
					if _, ok := group.Child(path[1]); ok {
						add(path[:2])
					}
				}
				// An enable option is a boolean everywhere.
				if _, ok := index.Type(path); ok && path[len(path)-1] != "enable" {
					add(path)
				}
			})
		})
	}
	nixos := filepath.Join(repos, "NixOS__nixpkgs", "nixos", "modules")
	wg.Go(func() { eachDeclared(filepath.Join(nixos, "services"), nearMiss) })
	wg.Go(func() {
		dirs, _ := os.ReadDir(nixos)
		for _, d := range dirs {
			if d.Name() != "services" {
				eachDeclared(filepath.Join(nixos, d.Name()), nearMiss)
			}
		}
	})
	eachNixFile(t, nixos, func(_ string, src []byte) {
		if !bytes.Contains(src, []byte("OptionModule")) {
			return
		}
		for _, m := range renamedOption.FindAllSubmatch(src, -1) {
			var path []string
			for _, name := range quotedName.FindAllSubmatch(m[1], -1) {
				path = append(path, string(name[1]))
			}
			nearMiss(path)
		}
	})
	wg.Wait()
	var missing []string
	for path := range want {
		if !otherOptions()[path] {
			missing = append(missing, path)
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		t.Errorf("options.txt lacks %d paths:\n%s", len(missing), strings.Join(missing, "\n"))
	}
}

// TestCorpusTypos plants one-letter typos in real files and checks the share that
// is caught, so that the checks do not become quiet by catching nothing.
func TestCorpusTypos(t *testing.T) {
	t.Parallel()
	dir, index := corpusOptions(t)
	root, _ := index.Root()
	f, err := os.Open(filepath.Join(dir, "data", "nixos-unstable-packages.json.br"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	packageIndex, err := packages.ParseStream(brotli.NewReader(f))
	if err != nil {
		t.Fatal(err)
	}
	data := snapshotOf(packageIndex)

	rng := rand.New(rand.NewSource(1))
	plant := func(src []byte, tree *syntax.Tree, r syntax.Range, name string) (string, *syntax.Tree) {
		typo := oneLetterTypo(rng, name)
		from, to := tree.OffsetAt(r.Start), tree.OffsetAt(r.End)
		return typo, mustParse(t, string(src[:from])+typo+string(src[to:]))
	}
	type score struct{ caught, planted int }
	var option, pkg score
	var missed []string
	files := 0
	entries, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range entries {
		switch repo.Name() {
		case "NixOS__nixpkgs", "nix-community__home-manager", "nix-darwin__nix-darwin", "LnL7__nix-darwin", "cachix__devenv":
			continue // not NixOS configurations
		case "input-output-hk__haskell.nix":
			continue // thousands of generated files
		}
		eachNixFile(t, filepath.Join(dir, "repos", repo.Name()), func(path string, src []byte) {
			files++
			if files%3 != 0 {
				return // a third of them is plenty
			}
			tree, err := syntax.Parse(src)
			if err != nil || tree.Root().HasError() {
				return
			}
			rel, _ := filepath.Rel(dir, path)

			type target struct {
				name string
				at   syntax.Range
			}
			var targets []target
			bindings, _ := gatherModuleBindings(tree, index)
			for _, b := range bindings {
				if _, ok := index.Type(b.segs); !ok {
					continue
				}
				cur := root
				for i, seg := range b.segs {
					next, ok := cur.Child(seg)
					if _, wild := cur.Wildcard(); wild || !ok || cur.HasDoc() {
						break
					}
					if i > 0 && plainName.MatchString(seg) {
						targets = append(targets, target{seg, b.ranges[i]})
					}
					cur = next
				}
			}
			for _, p := range oneOf(rng, targets) {
				typo, planted := plant(src, tree, p.at, p.name)
				if _, gated := gatherModuleBindings(planted, index); !gated {
					continue // no module without this name, so no check at all
				}
				option.planted++
				if slices.ContainsFunc(OptionDiagnostics(planted, index), func(d Diagnostic) bool { return d.Range.Start == p.at.Start }) {
					option.caught++
				} else {
					missed = append(missed, fmt.Sprintf("%s:%d %s for %s", rel, p.at.Start.Line+1, typo, p.name))
				}
			}

			targets = nil
			tree.Walk(func(n syntax.Node) bool {
				if n.Kind() == "select_expression" && n.ChildByFieldName("expression").Text() == "pkgs" {
					attrs := selectAttrpath(n)
					if name := attrs.Text(); plainName.MatchString(name) {
						if _, ok := packageIndex.Lookup([]string{name}); !ok {
							return true // a function or a set, which the data does not list
						}
						targets = append(targets, target{name, attrs.Range()})
					}
				}
				return true
			})
			for _, p := range oneOf(rng, targets) {
				_, planted := plant(src, tree, p.at, p.name)
				pkg.planted++
				if slices.ContainsFunc(PackageDiagnostics(planted, data), func(d Diagnostic) bool { return d.Range.Start == p.at.Start }) {
					pkg.caught++
				}
			}
		})
	}
	for _, s := range missed[:min(len(missed), 40)] {
		t.Log("missed ", s)
	}
	for _, s := range []struct {
		name string
		score
		want float64
	}{{"option", option, 0.8}, {"package", pkg, 0.6}} {
		share := float64(s.caught) / float64(s.planted)
		t.Logf("%s typos caught: %d of %d, %.0f%%", s.name, s.caught, s.planted, 100*share)
		if share < s.want {
			t.Errorf("%s typos: caught %.0f%%, want at least %.0f%%", s.name, 100*share, 100*s.want)
		}
	}
}
