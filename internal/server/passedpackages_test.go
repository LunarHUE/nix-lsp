package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

// lockWith renders a flake.lock with an input for each name. A ref of "" stands for an
// input that names only a revision, and one that starts with / follows another input.
func lockWith(t *testing.T, inputs map[string]string) string {
	refs, nodes := map[string]any{}, map[string]any{}
	for name, ref := range inputs {
		if target, ok := strings.CutPrefix(ref, "/"); ok {
			refs[name] = []string{target}
			continue
		}
		refs[name] = name
		original := map[string]string{"type": "github", "owner": "NixOS", "repo": "nixpkgs"}
		if ref == "" {
			original["rev"] = "ac62194c3917d5f474c1a844b6fd6da2db95077d"
		} else {
			original["ref"] = ref
		}
		nodes[name] = map[string]any{"original": original}
	}
	nodes["root"] = map[string]any{"inputs": refs}
	text, err := json.Marshal(map[string]any{"version": 7, "root": "root", "nodes": nodes})
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// packageTester has a root flake on nixos-unstable, where htop is 3.5.1, with more
// inputs. In nixos-26.05 it is 9.9.9.
func packageTester(t *testing.T, files map[string]string) (*passedTester, *fakeChannels) {
	t.Helper()
	fake := newFakeChannels(t)
	fake.bodies["nixos-26.05 packages"] = []byte(strings.ReplaceAll(string(fake.bodies["packages"]), "3.5.1", "9.9.9"))
	p := &passedTester{&ownTester{T: t, slotTester: &slotTester{handler: newTestHandler(), root: t.TempDir()}}}
	t.Cleanup(p.handler.Close)
	files["flake.lock"] = lockWith(t, map[string]string{
		"nixpkgs": "nixos-unstable", "nixpkgs-go": "nixos-unstable", "nixpkgs-cluster": "nixos-26.05", "stable": "/nixpkgs-cluster",
		"nixpkgs-pinned": "", "tool": "main",
	})
	for name, text := range files {
		writeFile(t, filepath.Join(p.root, filepath.FromSlash(name)), text)
	}
	p.handler.openDatasets(fake.fetch, t.TempDir())
	initWorkspace(t, p.handler, p.root)
	synctest.Wait()
	return p, fake
}

const (
	projectVersion = "3.5.1"
	clusterVersion = "9.9.9"
	noVersion      = "does not know the version"
)

func flakeWith(formals, body string) string {
	return "{\n  inputs = { };\n  outputs = { self, " + formals + "nixpkgs, ... }@inputs: let system = \"x86_64-linux\"; pkgs = nixpkgs.legacyPackages.${system}; in " + body + ";\n}\n"
}

func checkVersion(t *testing.T, got, want string) {
	t.Helper()
	for _, version := range []string{projectVersion, clusterVersion, noVersion} {
		if strings.Contains(got, version) != (version == want) {
			t.Errorf("hover = %q, want %q", got, want)
			return
		}
	}
}

// The package sets in flake.nix are those of its inputs.
func TestPackagesOfInputs(t *testing.T) {
	for _, tc := range []struct{ name, set, want string }{
		{"the project's", "nixpkgs.legacyPackages.${system}", projectVersion},
		{"the project's by inputs", "inputs.nixpkgs.legacyPackages.${system}", projectVersion},
		{"a formal", "nixpkgs-cluster.legacyPackages.${system}", clusterVersion},
		{"by inputs", "inputs.nixpkgs-cluster.legacyPackages.${system}", clusterVersion},
		{"by self", "self.inputs.nixpkgs-cluster.legacyPackages.x86_64-linux", clusterVersion},
		{"follows", "inputs.stable.legacyPackages.${system}", clusterVersion},
		{"on the project's channel", "inputs.nixpkgs-go.legacyPackages.${system}", projectVersion},
		{"imported", "import inputs.nixpkgs-cluster { inherit system; }", clusterVersion},
		{"a formal that is imported", "import nixpkgs-cluster { inherit system; }", clusterVersion},
		{"imported project", "import nixpkgs { inherit system; }", projectVersion},
		{"only a revision", "inputs.nixpkgs-pinned.legacyPackages.${system}", noVersion},
		{"not in the lock", "inputs.other.legacyPackages.${system}", noVersion},
		{"another flake", "inputs.tool.legacyPackages.${system}", noVersion},
		{"the inputs of another flake", "inputs.tool.inputs.nixpkgs.legacyPackages.${system}", noVersion},
		{"a value of the file", "(let nixpkgs-cluster = self.x; in nixpkgs-cluster.legacyPackages.${system})", noVersion},
		{"a function in the file", "(({ nixpkgs-cluster }: nixpkgs-cluster.legacyPackages.${system}) self)", noVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := packageTester(t, map[string]string{
					"flake.nix": flakeWith("nixpkgs-cluster, ", "{ a = let somePkgs = "+tc.set+"; in somePkgs.htop; }"),
				})
				checkVersion(t, p.hover("flake.nix", "in somePkgs.ht▮op"), tc.want)
				p.handler.Close()
			})
		})
	}
}

// What imports a flake input that is no nixpkgs is not a package set.
func TestImportOfAnotherInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := packageTester(t, map[string]string{
			"flake.nix": flakeWith("", "{ a = let some = import inputs.tool { }; in some.htop; }"),
		})
		if got := p.hover("flake.nix", "in some.ht▮op"); strings.Contains(got, "Interactive process viewer") {
			t.Errorf("hover = %q", got)
		}
		p.handler.Close()
	})
}

// The data for an input is loaded only when somebody asks about it.
func TestInputDataIsLazy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, fake := packageTester(t, map[string]string{
			"flake.nix": flakeWith("", "let some = inputs.nixpkgs-cluster.legacyPackages.${system}; in { a = some.htop; b = pkgs.htop; }"),
		})
		checkVersion(t, p.hover("flake.nix", "pkgs.ht▮op"), projectVersion)
		if n := fake.asked("nixos-26.05 packages"); n != 0 {
			t.Errorf("%d downloads before the question", n)
		}
		checkVersion(t, p.hover("flake.nix", "some.ht▮op"), clusterVersion)
		p.hover("flake.nix", "some.ht▮op")
		if n := fake.asked("nixos-26.05 packages"); n != 1 {
			t.Errorf("%d downloads", n)
		}
		p.handler.Close()
	})
}

// A called file gets the package set of its callers.
func TestPassedPackages(t *testing.T) {
	const cluster = "clusterPkgs = nixpkgs-cluster.legacyPackages.${system};"
	const plain = "{ clusterPkgs, ... }: { x = clusterPkgs.htop; }"
	for _, tc := range []struct {
		name, body, file string
		more             map[string]string
		want             string
	}{
		{name: "import", body: "import ./a.nix { " + cluster + " }", want: clusterVersion},
		{name: "the project's", body: "import ./a.nix { clusterPkgs = pkgs; }", want: projectVersion},
		{name: "imported nixpkgs", body: "import ./a.nix { clusterPkgs = import inputs.nixpkgs-cluster { }; }", want: clusterVersion},
		{name: "with", body: "import ./a.nix { " + cluster + " }", file: "{ clusterPkgs, ... }: with clusterPkgs; [ htop ]", want: clusterVersion},
		{name: "inherit", body: "import ./a.nix { " + cluster + " }", file: "{ clusterPkgs, ... }: { inherit (clusterPkgs) htop; }", want: clusterVersion},
		{name: "through a file", body: "import ./b.nix { " + cluster + " }", want: clusterVersion,
			more: map[string]string{"b.nix": "{ clusterPkgs }: import ./a.nix { inherit clusterPkgs; }"}},
		{name: "in a set", body: "import ./a.nix { ctx = { " + cluster + " }; }", file: "{ ctx }: { x = ctx.clusterPkgs.htop; }", want: clusterVersion},
		{name: "an input without a channel", body: "import ./a.nix { clusterPkgs = inputs.nixpkgs-pinned.legacyPackages.${system}; }", want: noVersion},
		{name: "callers that differ", body: "[ (import ./a.nix { " + cluster + " }) (import ./a.nix { clusterPkgs = pkgs; }) ]", want: noVersion},
		{name: "no caller", body: "{ }", want: noVersion},
		{name: "a default", body: "import ./a.nix { }", file: "{ clusterPkgs ? null }: { x = clusterPkgs.htop; }", want: noVersion},
		{name: "a caller in another flake", body: "{ }", want: noVersion, more: map[string]string{
			"sub/flake.nix": "{ outputs = { nixpkgs-cluster, ... }: import ../a.nix { clusterPkgs = nixpkgs-cluster.legacyPackages.x; }; }", "sub/flake.lock": lockFor("nixos-26.05")}},
		{name: "the project's of another flake", body: "{ }", want: noVersion, more: map[string]string{
			"sub/flake.nix": "{ outputs = { nixpkgs, ... }: import ../a.nix { clusterPkgs = nixpkgs.legacyPackages.x; }; }", "sub/flake.lock": lockFor("nixos-26.05")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if tc.file == "" {
					tc.file = plain
				}
				files := map[string]string{"flake.nix": flakeWith("nixpkgs-cluster, ", tc.body), "a.nix": tc.file}
				for name, text := range tc.more {
					files[name] = text
				}
				p, _ := packageTester(t, files)
				checkVersion(t, p.hover("a.nix", "ht▮op"), tc.want)
				p.handler.Close()
			})
		})
	}
}

// Completion must not show the version of the project's package for another set.
func TestCompletionOfInputPackages(t *testing.T) {
	for _, tc := range []struct{ name, set, use, want string }{
		{"project", "nixpkgs", "x.hto▮", projectVersion},
		{"input", "inputs.nixpkgs-cluster", "x.hto▮", clusterVersion},
		{"with", "inputs.nixpkgs-cluster", "with x; hto▮", clusterVersion},
		{"input without a channel", "inputs.nixpkgs-pinned", "x.hto▮", ""},
		{"with without a channel", "inputs.nixpkgs-pinned", "with x; hto▮", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _ := packageTester(t, map[string]string{
					"flake.nix": flakeWith("", "{ a = let x = "+tc.set+".legacyPackages.${system}; in "+strings.Replace(tc.use, "▮", "", 1)+"; }"),
				})
				pos := p.find("flake.nix", "in "+tc.use)
				var item *CompletionItem
				for range 2 { // the first one only asks for the data
					if list := requestCompletionList(t, p.handler, p.uri("flake.nix"), pos.Line, pos.Character); list != nil {
						for _, i := range list.Items {
							if i.Label == "htop" {
								item = &i
							}
						}
					}
					synctest.Wait()
				}
				if item == nil {
					t.Fatal("htop is not offered")
				}
				answer, err := p.handler.Handle(t.Context(), "completionItem/resolve", mustJSON(t, item))
				if err != nil {
					t.Fatal(err)
				}
				text := string(mustJSON(t, answer))
				for _, version := range []string{projectVersion, clusterVersion} {
					if strings.Contains(text, version) != (version == tc.want) {
						t.Errorf("item = %s, want version %q", text, tc.want)
					}
				}
				p.handler.Close()
			})
		})
	}
}
