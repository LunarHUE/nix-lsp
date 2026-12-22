package scopes

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// class_test.go checks rules that hold for every input, over the example files.

func exampleSources(t *testing.T) map[string]string {
	t.Helper()
	sources := make(map[string]string)
	root := filepath.Join("..", "..", "..", "examples")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".nix" {
			return err
		}
		src, err := os.ReadFile(path)
		sources[path] = string(src)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		t.Fatal("no example files")
	}
	return sources
}

// TestGlobalsMatchNix compares the table with the names nix-instantiate resolves.
// Extra `__` names are fine, because Nix versions differ in those.
func TestGlobalsMatchNix(t *testing.T) {
	nix, err := exec.LookPath("nix-instantiate")
	if err != nil {
		t.Skip("nix-instantiate is not installed")
	}
	eval := func(expr string) []string {
		cmd := exec.Command(nix, "--eval", "--strict", "--expr", expr)
		cmd.Env = append(os.Environ(), "NIX_STATE_DIR="+t.TempDir(), "NIX_STORE_DIR=/nix/store")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("nix-instantiate: %v\n%s", err, stderr.String())
		}
		return strings.Fields(strings.Trim(strings.TrimSpace(string(out)), `"`))
	}
	names := eval(`builtins.concatStringsSep " " (builtins.attrNames builtins)`)
	for _, name := range names {
		if globalNames[name] == globalNames["__"+name] {
			t.Errorf("%s: plain = %v and prefixed = %v, want exactly one", name, globalNames[name], globalNames["__"+name])
		}
	}
	for name := range globalNames {
		if !strings.HasPrefix(name, "__") && !slices.Contains(names, name) {
			t.Errorf("%s is not a builtin", name)
		}
	}
	// Every plain name must parse without `builtins.`, and no other may.
	for _, name := range names {
		plain := exec.Command(nix, "--parse", "--expr", name).Run() == nil
		if globalNames[name] != plain {
			t.Errorf("%s: plain = %v, Nix says %v", name, globalNames[name], plain)
		}
	}
}

func TestLegacyLetScope(t *testing.T) {
	f := analyze(t, "let { a = b; b = 1; body = a; unused = 2; }")
	for _, r := range f.References {
		if r.Target == nil || r.Target.Kind != RecAttr {
			t.Errorf("%s does not resolve to its attribute", r.Name)
		}
	}
	if len(f.References) != 2 {
		t.Errorf("references = %d, want 2", len(f.References))
	}
}

// TestCaretStartAndEndAgree checks that the caret names the same symbol on either
// side of an identifier.
func TestCaretStartAndEndAgree(t *testing.T) {
	for path, src := range exampleSources(t) {
		f := analyze(t, src)
		check := func(r syntax.Range) {
			start, _ := f.SymbolAt(r.Start)
			end, ok := f.SymbolAt(r.End)
			if !ok || start != end || start.Range() != r {
				t.Errorf("%s: %v names different symbols at its two ends", path, r)
			}
		}
		for _, r := range f.References {
			check(r.Range)
		}
		for _, b := range f.Bindings {
			if !b.Dynamic {
				check(b.NameRange)
			}
		}
	}
}

// TestOccurrencesAreSymmetric checks that every use a symbol lists leads back to
// its definition, and that the definition lists the use.
func TestOccurrencesAreSymmetric(t *testing.T) {
	for path, src := range exampleSources(t) {
		f := analyze(t, src)
		for _, r := range f.References {
			symbol, _ := f.SymbolAt(r.Range.Start)
			def := symbol.Definition()
			if def == nil {
				continue
			}
			at, _ := f.SymbolAt(def.NameRange.Start)
			if _, refs := at.Occurrences(); !slices.Contains(refs, r) {
				t.Errorf("%s: %s at %v is missing from its definition's occurrences", path, r.Name, r.Range)
			}
		}
	}
}

// TestWrappersKeepTopLevel checks that wrappers which pass a value through change
// neither what the file defines nor where.
func TestWrappersKeepTopLevel(t *testing.T) {
	wrappers := []string{"(%)", "# comment\n%", "let unused = 1; in %", "with { }; %", "assert true; %"}
	found := 0
	for path, src := range exampleSources(t) {
		plain := analyze(t, src)
		args := 0
		if syntax.Unwrap(plain.body).Kind() == "function_expression" {
			args = 1
		}
		for _, wrapper := range wrappers {
			wrapped := strings.Replace(wrapper, "%", src+"\n", 1)
			f := analyze(t, wrapped)
			for _, b := range plain.Bindings {
				want, ok := plain.ResolveTop([]string{b.Name}, args)
				got, gotOK := f.ResolveTop([]string{b.Name}, args)
				if ok != gotOK || want.Import.Kind != got.Import.Kind || length(want.Range) != length(got.Range) {
					t.Errorf("%s in %q: %s = %v, want %v", path, wrapper, b.Name, got, want)
				}
				if ok {
					found++
				}
			}
		}
	}
	if found == 0 {
		t.Error("no example resolved at all")
	}
}

// length measures a range within one line, which is where names are.
func length(r syntax.Range) int {
	return r.End.Character - r.Start.Character
}

// TestBrokenTreesStayUsable cuts every example short at many places. Nothing may
// panic, and references must stay sorted for the position lookup.
func TestBrokenTreesStayUsable(t *testing.T) {
	for path, src := range exampleSources(t) {
		step := len(src)/60 + 1
		for cut := 0; cut < len(src); cut += step {
			for _, broken := range []string{src[:cut], src[cut:], src[:cut] + src[min(cut+step/2+1, len(src)):]} {
				f := analyze(t, broken)
				if !sort.SliceIsSorted(f.References, func(i, j int) bool {
					return positionLess(f.References[i].Range.Start, f.References[j].Range.Start)
				}) {
					t.Fatalf("%s cut at %d: references are not in source order", path, cut)
				}
				for _, r := range f.References {
					symbol, ok := f.SymbolAt(r.Range.Start)
					if !ok {
						t.Fatalf("%s cut at %d: no symbol at %s", path, cut, r.Name)
					}
					symbol.Occurrences()
					f.WithOrigins(r)
				}
				for _, b := range f.Bindings {
					f.Resolve(f.Origin(b.Value), []string{"a"})
				}
				f.ResolveTop([]string{"a"}, 1)
			}
		}
	}
}
