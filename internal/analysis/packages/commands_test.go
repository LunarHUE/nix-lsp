package packages

import (
	"slices"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	program := func(attr, command string) string {
		return `"` + attr + `": {"pname": "p", "version": "1", "meta": {"mainProgram": ` + command + `}}`
	}
	ix, err := ParseStream(strings.NewReader(`{"packages": {` + strings.Join([]string{
		program("ripgrep", `"rg"`),
		program("neovim-unwrapped", `"nvim"`),
		program("neovim", `"nvim"`),
		program("htop", `"htop"`),
		program("top-tools", `"htop"`),
		program("haskellPackages.ripgrep", `"rg"`),
		program("spaced", `"two words"`),
		program("empty", `""`),
		program("odd", `["odd"]`),
		program("j1", `"java"`), program("j2", `"java"`), program("j3", `"java"`),
		program("j4", `"java"`), program("j5", `"java"`), program("j66", `"java"`),
	}, ",") + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(slices.Clone(ix.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	for _, ix := range []*Index{ix, reopened} {
		for command, want := range map[string][]string{
			"rg":        {"ripgrep"},
			"nvim":      {"neovim", "neovim-unwrapped"},
			"java":      {"j1", "j2", "j3", "j4", "j5"},
			"htop":      nil, // there is a package of that name
			"r":         nil,
			"rg ":       nil,
			"zz":        nil,
			"":          nil,
			"two words": nil,
			"two":       nil,
			"odd":       nil,
		} {
			if got := ix.Commands(command); !slices.Equal(got, want) {
				t.Errorf("Commands(%q) = %q, want %q", command, got, want)
			}
		}
		if ix.Len() != 15 {
			t.Errorf("Len = %d", ix.Len())
		}
	}
	if got := (*Index)(nil).Commands("rg"); got != nil {
		t.Errorf("nil index has %q", got)
	}
}

func TestOpenRejectsDamagedCommands(t *testing.T) {
	ix, err := ParseStream(strings.NewReader(`{"packages": {"ripgrep": {"meta": {"mainProgram": "rg"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	good := ix.Bytes()
	for i := range good {
		bad := slices.Clone(good)
		bad[i] ^= 1
		if _, err := Open(bad); err == nil {
			t.Fatalf("byte %d of %d changed unnoticed", i, len(good))
		}
		if _, err := Open(good[:i]); err == nil {
			t.Fatalf("cut to %d bytes unnoticed", i)
		}
	}
}
