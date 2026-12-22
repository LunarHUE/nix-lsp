package flake

import (
	"slices"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parsed(t *testing.T, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestDialectDiagnostics(t *testing.T) {
	src := `# comment
{
  inputs.self.submodules = true;
  inputs.self = { lfs = true; };
  outputs = { self }: { };
}`
	for _, tt := range []struct {
		version  string
		features []string
		want     []string
	}{
		{"2.30", []string{"flakes"}, nil},
		{"2.30", nil, []string{"reading flake.nix needs the experimental feature 'flakes', which is off in Nix 2.30"}},
		{"2.3", nil, []string{"reading flake.nix needs Nix 2.4 or later, and this is Nix 2.3"}},
		{"determinate-3.11", nil, nil},
		{"2.26", []string{"flakes"}, []string{
			"inputs.self.submodules needs Nix 2.27 or later, and this is Nix 2.26",
			"inputs.self.lfs needs Nix 2.27 or later, and this is Nix 2.26"}},
		{"lix-2.94", []string{"flakes"}, []string{
			"inputs.self.submodules needs the experimental feature 'flake-self-attrs', which is off in Lix 2.94",
			"inputs.self.lfs needs the experimental feature 'flake-self-attrs', which is off in Lix 2.94"}},
		{"lix-2.94", []string{"flakes", "flake-self-attrs"}, nil},
	} {
		d, err := dialect.Parse(tt.version)
		if err != nil {
			t.Fatal(err)
		}
		tree := parsed(t, src)
		var got []string
		for _, diagnostic := range DialectDiagnostics(d.WithFeatures(tt.features, nil), tree, AnalyzeInputs(tree)) {
			got = append(got, diagnostic.Message)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s %v:\ngot  %q\nwant %q", tt.version, tt.features, got, tt.want)
		}
		if got := DialectDiagnostics(d, tree, AnalyzeInputs(tree)); tt.version == "2.30" && len(got) > 0 {
			t.Errorf("%s with unknown features reports %v", tt.version, got)
		}
	}
	tree := parsed(t, src)
	if got := DialectDiagnostics(dialect.Dialect{}, tree, AnalyzeInputs(tree)); len(got) > 0 {
		t.Errorf("a guess reports %v", got)
	}
}

func TestSelfIsNotAnInput(t *testing.T) {
	file := AnalyzeInputs(parsed(t, `{
  inputs.self.submodules = true;
  inputs.a.url = "path:./a";
  outputs = { self, a }: { };
}`))
	if len(file.Inputs) != 1 || file.Inputs[0].Name != "a" {
		t.Fatalf("inputs = %v, want only a", file.Inputs)
	}
	if got := Diagnostics(file, lockWith("a"), true); len(got) > 0 {
		t.Errorf("diagnostics = %v, want none", got)
	}
}

func TestFeatures(t *testing.T) {
	for src, want := range map[string][]string{
		`{ nixConfig.extra-experimental-features = "flakes pipe-operators"; }`:                             {"pipe-operators"},
		`{ nixConfig = { extra-experimental-features = [ "nix-command" "ca-derivations" "cgroups" ]; }; }`: {"ca-derivations", "cgroups"},
		`{ nixConfig = { experimental-features = "pipe-operator"; other = "x"; }; }`:                       {"pipe-operator"},
		`{ nixConfig.extra-experimental-features = "a ${b}"; }`:                                            nil,
		`{ nixConfig = x; outputs = 1; }`:                                                                  nil,
		`{ }`:                                                                                              nil,
		``:                                                                                                 nil,
	} {
		if got := Features(parsed(t, src)); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", src, got, want)
		}
	}
}
