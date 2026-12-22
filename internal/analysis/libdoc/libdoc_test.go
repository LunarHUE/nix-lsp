package libdoc

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func lookup(t *testing.T, path string) Entry {
	t.Helper()
	e, ok := Lookup(strings.Split(path, "."))
	if !ok {
		t.Fatalf("lib.%s is missing", path)
	}
	return e
}

// A name in extraDocs that the index no longer has, or that got a doc comment, would
// never show.
func TestExtraDocs(t *testing.T) {
	for path, doc := range extraDocs {
		if e := lookup(t, path); e.Kind != Value || e.Doc != doc {
			t.Errorf("%s has %c %q", path, e.Kind, e.Doc)
		}
	}
	for path := range flakeOnly {
		if Has(strings.Split(path, ".")) {
			t.Errorf("%s is in the index", path)
		}
	}
}

func TestLookup(t *testing.T) {
	tests := []struct {
		path string
		kind Kind
		// header is the signature, and typ the start of the type.
		header, typ string
	}{
		{"strings.join", Function, "lib.join sep list", "join :: String -> [String] -> String"},
		{"join", Function, "lib.join sep list", "join ::"},
		{"attrByPath", Function, "lib.attrsets.attrByPath attrPath default set", "attrByPath ::"},
		{"path.subpath.join", Function, "lib.path.subpath.join subpaths", ""},
		{"fileset.toSource", Function, "lib.fileset.toSource { root, fileset }", "toSource ::"},
		// The source leaves out the argument, and the documentation has it.
		{"toLower", Function, "lib.strings.toLower s", "toLower :: String -> String"},
		{"licenses.mit", Set, "", ""},
		{"platforms.linux", Value, "", ""},
		{"types.str", Value, "", ""},
		{"nixosSystem", Function, "lib.nixosSystem args", "nixosSystem ::"},
		{"strings", Set, "", ""},
	}
	for _, tc := range tests {
		e := lookup(t, tc.path)
		header := ""
		if e.Signature != nil {
			header = e.Signature.Header()
		}
		if e.Kind != tc.kind || header != tc.header || !strings.HasPrefix(e.Type, tc.typ) {
			t.Errorf("%s: got %c %q %q, want %c %q %q", tc.path, e.Kind, header, e.Type, tc.kind, tc.header, tc.typ)
		}
	}
	if e := lookup(t, "head"); e.Kind != Builtin || e.Builtin != "head" {
		t.Errorf("head: got %c %q, want the builtin", e.Kind, e.Builtin)
	}
	if e := lookup(t, "join"); !strings.HasPrefix(e.Doc, "Concatenates") || strings.Contains(e.Doc, "# Type") || strings.Contains(e.Doc, ":::") {
		t.Errorf("join has the documentation %q", e.Doc)
	}
	for _, path := range []string{"", "strings.", "joi", "strings.join.x", "nothing", "zzz"} {
		if e, ok := Lookup(strings.Split(path, ".")); ok {
			t.Errorf("%q: got %v, want nothing", path, e)
		}
	}
}

// TestTable checks every line of the generated files.
func TestTable(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(index, "\n"), "\n")
	if !sort.StringsAreSorted(lines) {
		t.Error("index.txt is not sorted")
	}
	functions, typed := 0, 0
	for _, line := range lines {
		path, _, _ := strings.Cut(line, " ")
		e := lookup(t, path)
		if strings.Count("\n"+e.Doc, "\n```")%2 != 0 {
			t.Errorf("%s has half a code block in its documentation", path)
		}
		if e.Kind != Function {
			continue
		}
		functions++
		if e.Type != "" {
			typed++
		}
		if e.Signature == nil || len(e.Signature.Params) == 0 {
			t.Errorf("%s has no arguments", path)
		}
	}
	if functions < 800 || typed*2 < functions {
		t.Errorf("%d functions and %d types, want at least 800 and half", functions, typed)
	}
}

func TestComplete(t *testing.T) {
	names := func(path []string, prefix string) []string {
		var names []string
		for _, n := range Complete(path, prefix) {
			names = append(names, n.Name)
		}
		return names
	}
	if got, want := names([]string{"strings"}, "hasP"), []string{"hasPrefix"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := names(nil, "conc"), []string{"concat", "concatAttrValues"}; len(got) < 5 || !slices.Equal(got[:2], want) {
		t.Errorf("got %q, want %q first", got, want)
	}
	if got := names([]string{"strings"}, ""); len(got) < 80 || !sort.StringsAreSorted(got) {
		t.Errorf("got %d names below lib.strings", len(got))
	}
	all := names(nil, "")
	if !slices.Contains(all, "zipLists") || !slices.Contains(all, "add") || len(slices.Compact(slices.Clone(all))) != len(all) {
		t.Errorf("got %d names below lib", len(all))
	}
	for _, path := range [][]string{{"nothing"}, {"strings", "join"}} {
		if got := names(path, ""); got != nil {
			t.Errorf("%q: got %q", path, got)
		}
	}
}

func TestBuilder(t *testing.T) {
	want := map[string]string{
		"stdenv.mkDerivation":           "stdenv.mkDerivation { pname, version, ... }",
		"mkShell":                       "mkShell { ... }",
		"buildGoModule":                 "buildGoModule { vendorHash, pname, version, ... }",
		"rustPlatform.buildRustPackage": "rustPlatform.buildRustPackage { pname, version, ... }",
		"buildNpmPackage":               "buildNpmPackage { pname, version, ... }",
		"mkDerivation":                  "",
		"build":                         "",
	}
	for path, want := range want {
		got := ""
		f := Builder(strings.Split(path, "."))
		if f != nil {
			got = f.Header()
			seen := make(map[string]bool)
			for _, formal := range f.Params[0].Formals {
				if seen[formal.Name] || formal.Doc == "" {
					t.Errorf("%s: %q is there twice or has no text", path, formal.Name)
				}
				seen[formal.Name] = true
			}
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

// TestDecodeAllocation keeps a question to one record. Decoding all of them would
// take megabytes.
func TestDecodeAllocation(t *testing.T) {
	r := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Lookup([]string{"strings", "join"})
		}
	})
	if got := r.AllocedBytesPerOp(); got > 200_000 {
		t.Errorf("one lookup allocates %d bytes", got)
	}
}
