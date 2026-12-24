package flake

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const sharedLock = `{"version":7,"root":"root","nodes":{
  "root":{"inputs":{"nixpkgs":"nixpkgs_2","hm":"hm","utils":"utils","done":"done","alias":["nixpkgs"]}},
  "nixpkgs_2":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"b"}},
  "nixpkgs":{"locked":{"type":"github","owner":"nixos","repo":"nixpkgs","rev":"a"}},
  "fork":{"locked":{"type":"github","owner":"me","repo":"nixpkgs","rev":"a"}},
  "subdir":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","dir":"lib","rev":"a"}},
  "host":{"locked":{"type":"github","host":"git.example.org","owner":"NixOS","repo":"nixpkgs","rev":"a"}},
  "source":{"flake":false,"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"a"}},
  "tarball":{"locked":{"type":"tarball","url":"https://example.org/nixpkgs.tar.gz"}},
  "systems":{"locked":{"type":"github","owner":"nix-systems","repo":"default","rev":"a"}},
  "hm":{"inputs":{"nixpkgs":"CHILD","systems":"systems"},"locked":{"type":"github","owner":"x","repo":"hm"}},
  "utils":{"inputs":{"pkgs":"nixpkgs"},"locked":{"type":"github","owner":"x","repo":"utils"}},
  "done":{"inputs":{"nixpkgs":["nixpkgs"]},"locked":{"type":"github","owner":"x","repo":"done"}}}}`

func duplicates(t *testing.T, src, child string) []string {
	t.Helper()
	lock, err := ParseLock([]byte(strings.Replace(sharedLock, "CHILD", child, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return duplicatesIn(t, src, lock)
}

func duplicatesIn(t *testing.T, src string, lock *Lock) (got []string) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range Duplicates(tree, analyze(t, src), lock) {
		got = append(got, fmt.Sprintf("%s.%s -> %s", d.Input.Name, d.Child, d.Target))
	}
	return got
}

func TestDuplicates(t *testing.T) {
	const np, hm = `inputs.nixpkgs.url = "github:NixOS/nixpkgs"; `, `inputs.hm.url = "github:x/hm"; `
	for _, tc := range []struct {
		name, inputs, child string
		want                []string
	}{
		{"same name", np + hm, "nixpkgs", []string{"hm.nixpkgs -> nixpkgs"}},
		{"another name, same repository", np + `inputs.utils.url = "github:x/utils"; `, "nixpkgs", []string{"utils.pkgs -> nixpkgs"}},
		{"already follows in the lock", np + `inputs.done.url = "github:x/done"; `, "nixpkgs", nil},
		{"already follows in the file", np + hm + `inputs.hm.inputs.nixpkgs.follows = "nixpkgs"; `, "nixpkgs", nil},
		{"target is not declared", hm, "nixpkgs", nil},
		{"target follows something", hm + `inputs.alias.follows = "x"; `, "nixpkgs", nil},
		{"fork", np + hm, "fork", nil},
		{"another directory", np + hm, "subdir", nil},
		{"another host", np + hm, "host", nil},
		{"not a flake", np + hm, "source", nil},
		{"tarball", np + hm, "tarball", nil},
		{"same entry", np + hm, "nixpkgs_2", nil},
		{"missing entry", np + hm, "gone", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := duplicates(t, "{ "+tc.inputs+"outputs = _: { }; }", tc.child)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	if got := Duplicates(nil, analyze(t, "{ }"), nil); got != nil {
		t.Errorf("nil lock: got %+v", got)
	}
}

// TestDuplicatesHeedComments has the ways authors say that an input keeps its own copy.
func TestDuplicatesHeedComments(t *testing.T) {
	for _, tc := range []struct {
		name, inputs string
		offered      bool
	}{
		{"above", "# No `inputs.nixpkgs.follows`: it needs its own.\nhm.url = \"a\";", false},
		{"above, in several lines", "# No `inputs.nixpkgs.follows`:\n#\n# it needs its own.\nhm.url = \"a\";", false},
		{"block comment", "/* no follows */\nhm.url = \"a\";", false},
		{"at the end of the line", "hm.url = \"a\"; # no follows", false},
		{"in the input", "hm = {\n# no follows here\nurl = \"a\"; };", false},
		{"elsewhere, by name", "# x follows nixpkgs; hm brings its own\nx.url = \"b\";\nhm.url = \"a\";", false},
		{"about something else", "# Pinned to a release.\nhm.url = \"a\";", true},
		{"about another input", "# no follows\nx.url = \"b\";\nhm.url = \"a\";", true},
		{"after another input", "x.url = \"b\"; # no follows\nhm.url = \"a\";", true},
		{"part of a name", "# hm-extra follows nothing\nx.url = \"b\";\nhm.url = \"a\";", true},
		{"in a string", "x.url = \"# hm follows\";\nhm.url = \"a\";", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := duplicates(t, "{ inputs = { nixpkgs.url = \"n\";\n"+tc.inputs+"\n}; outputs = _: { }; }", "nixpkgs")
			if (len(got) == 1) != tc.offered {
				t.Errorf("got %q, want offered = %v", got, tc.offered)
			}
		})
	}
}

// TestDuplicatesKeepTheBranch has two inputs for two branches of one repository. An
// input on the second branch must not be moved to the first because of its name.
func TestDuplicatesKeepTheBranch(t *testing.T) {
	const both = `{ inputs = { nixpkgs.url = "s"; unstable.url = "u"; hm.url = "h"; }; outputs = _: { }; }`
	const one = `{ inputs = { nixpkgs.url = "s"; hm.url = "h"; }; outputs = _: { }; }`
	for _, tc := range []struct {
		name, src, branch string
		want              []string
	}{
		{"same branch", both, "stable", []string{"hm.nixpkgs -> nixpkgs"}},
		{"branch of the other input", both, "unstable", nil},
		{"branch of neither", both, "older", []string{"hm.nixpkgs -> nixpkgs"}},
		{"only one to follow", one, "unstable", []string{"hm.nixpkgs -> nixpkgs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := func(ref, rev string) string {
				return `{"original":{"type":"github","owner":"NixOS","repo":"nixpkgs","ref":"` + ref +
					`"},"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"` + rev + `"}}`
			}
			lock, err := ParseLock([]byte(`{"version":7,"root":"root","nodes":{
  "root":{"inputs":{"nixpkgs":"nixpkgs","unstable":"unstable","hm":"hm"}},
  "nixpkgs":` + node("stable", "a") + `,"unstable":` + node("unstable", "b") + `,"own":` + node(tc.branch, "c") + `,
  "hm":{"inputs":{"nixpkgs":"own"},"locked":{"type":"github","owner":"x","repo":"hm"}}}}`))
			if err != nil {
				t.Fatal(err)
			}
			if got := duplicatesIn(t, tc.src, lock); !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDuplicateSlot(t *testing.T) {
	for _, tc := range []struct{ name, src, after, path string }{
		{"dotted", `{ inputs.hm.url = "a"; inputs.x.url = "b"; }`, `inputs.hm.url = "a";`, "inputs hm inputs nixpkgs follows"},
		{"last of several", `{ inputs.hm.url = "a"; inputs.hm.flake = true; }`, `inputs.hm.flake = true;`, "inputs hm inputs nixpkgs follows"},
		{"in inputs", `{ inputs = { hm.url = "a"; }; }`, `hm.url = "a";`, "hm inputs nixpkgs follows"},
		{"in the input", `{ inputs = { hm = { url = "a"; }; }; }`, `url = "a";`, "inputs nixpkgs follows"},
		{"in its inputs", `{ inputs.hm = { url = "a"; inputs = { u.follows = "u"; }; }; }`, `u.follows = "u";`, "nixpkgs follows"},
		{"nearest wins", `{ inputs.hm = { url = "a"; }; inputs.hm.flake = true; }`, `url = "a";`, "inputs nixpkgs follows"},

		{"exists", `{ inputs.hm.url = "a"; inputs.hm.inputs.nixpkgs.follows = "n"; }`, "", ""},
		{"exists nested", `{ inputs.hm = { url = "a"; inputs = { nixpkgs = { follows = "n"; }; }; }; }`, "", ""},
		{"child has a url", `{ inputs.hm.url = "a"; inputs.hm.inputs.nixpkgs.url = "n"; }`, "", ""},
		{"computed inputs", `{ inputs.hm.url = "a"; inputs.hm.inputs = f 1; }`, "", ""},
		{"computed input", `{ inputs = { hm = f 1; }; }`, "", ""},
		{"computed name", `{ inputs = { hm.url = "a"; ${x}.url = "b"; }; }`, "", ""},
		{"inherited", `{ inputs = { hm.url = "a"; inherit hm; }; }`, "", ""},
		{"syntax error", `{ inputs.hm.url = "a" inputs.hm.flake = ; }`, "", ""},
		{"no such input", `{ inputs.x.url = "a"; }`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := syntax.Parse([]byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			d := Duplicate{Input: &Input{Name: "hm"}, Child: "nixpkgs", Target: "nixpkgs"}
			after, path, ok := d.Slot(tree)
			if ok != (tc.after != "") {
				t.Fatalf("ok = %v, after %q", ok, tc.src[after.Start():after.End()])
			}
			if got := tc.src[after.Start():after.End()]; got != tc.after || strings.Join(path, " ") != tc.path {
				t.Errorf("got %q %q, want %q %q", got, path, tc.after, tc.path)
			}
		})
	}
}
