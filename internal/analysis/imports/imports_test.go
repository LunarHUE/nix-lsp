package imports

import (
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func literals(t *testing.T, find func(*syntax.Tree) []Ref, source string) []string {
	t.Helper()
	tree, err := syntax.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, ref := range find(tree) {
		if text := source[tree.OffsetAt(ref.Range.Start):tree.OffsetAt(ref.Range.End)]; text != ref.Literal {
			t.Errorf("%q: the range of %s covers %q", source, ref.Literal, text)
		}
		found = append(found, ref.Literal)
	}
	return found
}

func TestRefs(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{"import ./module.nix", []string{"./module.nix"}},
		{"import (./x.nix)", []string{"./x.nix"}},
		{"pkgs.callPackage ./pkg {}", []string{"./pkg"}},
		{"{ imports = [ ./a.nix ./b.nix ]; }", []string{"./a.nix", "./b.nix"}},
		{"{\n  imports = [\n    ./a.nix\n    (./b.nix)\n  ];\n}", []string{"./a.nix", "./b.nix"}},
		{"{ a = ./not-imported.nix; }", nil},
		{"# import ./commented.nix\n\"import ./string.nix\"\n", nil},
		{`"${import ./not-static.nix} ./also-not-import.nix"`, nil},
	} {
		if got := literals(t, Refs, tc.source); !slices.Equal(got, tc.want) {
			t.Errorf("Refs(%q) = %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestAllRefs(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   []string
	}{
		{"{ nixosModules.web-service = ./modules/service.nix; }", []string{"./modules/service.nix"}},
		{"{ imports = [ ./a.nix ]; b = import ./b; }", []string{"./a.nix", "./b"}},
		{`{ a = "${./in/string} ./b"; ${./c} = f (./d) [ ./e ./f ]; }`, []string{"./d", "./e", "./f"}},
		{"{ a = ./x/${n}.nix; b = <nixpkgs>; c = ~/home.nix; }", nil},
	} {
		if got := literals(t, AllRefs, tc.source); !slices.Equal(got, tc.want) {
			t.Errorf("AllRefs(%q) = %q, want %q", tc.source, got, tc.want)
		}
		tree, err := syntax.Parse([]byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		for at := range len(tc.source) + 1 {
			var want Ref
			for _, ref := range AllRefs(tree) {
				if tree.OffsetAt(ref.Range.Start) <= at && at < tree.OffsetAt(ref.Range.End) {
					want = ref
				}
			}
			if got, ok := RefAt(tree, at); got != want || ok != (want != Ref{}) {
				t.Errorf("RefAt(%q, %d) = %v %v, want %v", tc.source, at, got, ok, want)
			}
		}
	}
}
