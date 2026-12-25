package flakeref

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestFind(t *testing.T) {
	const flake = `{ outputs = { self, nixpkgs }: {
  packages.x86_64-linux = { web = 1; both = { a = 1; }; tool = 1; my = 1; };
  packages.aarch64-linux = { arm = 1; };
  legacyPackages.x86_64-linux = { both = { b = 1; }; pre = { x = 1; }; web = 1; };
  devShells.x86_64-linux = { web = 1; ci = 1; };
  apps.x86_64-linux = { go = 1; };
  checks.x86_64-linux = { web = 1; };
  templates.go = 1;
  nixosConfigurations = { "my.host" = 1; my = 1; };
  homeConfigurations = nixpkgs.lib.genAttrs (import ./users.nix) (x: x);
  lib.x = 1;
}; }`
	tree, err := syntax.Parse([]byte(flake))
	if err != nil {
		t.Fatal(err)
	}
	read := outputs.NewReader("/w/flake.nix", func(path string) (string, *syntax.Tree, *scopes.File) {
		return path, tree, scopes.Analyze(tree)
	}, nil)
	for script, want := range map[string]string{
		"nix build .#web":                        "packages ${system} web",
		"nix develop .#web":                      "devShells ${system} web",
		"nix develop .#tool":                     "packages ${system} tool",
		"nix run .#go":                           "apps ${system} go",
		"nix run .#web":                          "packages ${system} web",
		"nix build .#go":                         "absent",
		"nix build .#ci":                         "absent",
		"nix build .#pre.x":                      "legacyPackages ${system} pre x",
		"nix build .#both.b":                     "unsure",
		"nix eval .#lib.x":                       "lib x",
		"nix eval .#.lib.x":                      "lib x",
		"nix eval .#.web":                        "absent",
		"nix build .#arm":                        "packages ${system} arm",
		"nix build --system x86_64-linux .#arm":  "absent",
		"nix build .#checks.x86_64-linux.web":    "checks x86_64-linux web",
		"nix flake init -t .#go":                 "templates go",
		"nixos-rebuild switch --flake .#my.host": "nixosConfigurations my.host",
		"x=.#tool":                               "packages ${system} tool",
		"x=.#web":                                "unsure",
		"x=.#ci":                                 "devShells ${system} ci",
		"x=.#go":                                 "unsure",
		"x=.#my":                                 "unsure",
		"x=.#none":                               "absent",
		"x=.#checks.x86_64-linux.web":            "checks x86_64-linux web",
	} {
		refs := Read("x.sh", []byte(script))
		if len(refs) != 1 {
			t.Errorf("%s: %v", script, refs)
			continue
		}
		path, answer := refs[0].Find(read)
		got := map[Answer]string{Unsure: "unsure", Absent: "absent", Found: strings.Join(path, " ")}[answer]
		if got != want {
			t.Errorf("%s: %q, want %q", script, got, want)
		}
	}
}
