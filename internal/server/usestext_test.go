package server

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutputReferencesInText(t *testing.T) {
	type files = map[string]string
	const flake = "{ outputs = { self }: {\n packages.x86_64-linux.we|b = 1;\n packages.x86_64-linux.docs = 1;\n devShells.x86_64-linux.web = 2;\n}; }"
	other := func(names string) string { return "{ outputs = { self }: {" + names + "}; }" }
	for _, tc := range []struct {
		name  string
		files files
		want  string
	}{
		{"commands", files{
			"flake.nix":                flake,
			"a.sh":                     "nix build .#web .#docs\nnix develop .#web\nnix build nixpkgs#web # .#web",
			".github/workflows/ci.yml": "jobs:\n  a:\n    steps:\n      - run: nix build .#packages.x86_64-linux.web\n",
			"Makefile":                 "a:\n\tnix run .#web",
			"justfile":                 "a:\n  nix build .#web",
			"README.md":                "Run `nix build .#web`.",
			"notes.txt":                "nix build .#web",
			"b.nix":                    "{ self }: self.packages.x86_64-linux.web",
		}, ".github/workflows/ci.yml:4 Makefile:2 README.md:1 a.sh:1 b.nix:1 justfile:2"},
		{"from a use", files{
			"flake.nix": "{ outputs = { self }: {\n packages.x86_64-linux.web = 1;\n x = self.packages.x86_64-linux.we|b; }; }",
			"a.sh":      "nix build .#web",
		}, "flake.nix:3 a.sh:1"},
		{"part of an output", files{
			"flake.nix": "{ outputs = { self }: {\n legacyPackages.x86_64-linux.pre = { a| = 1; };\n}; }",
			"a.sh":      "nix build .#pre.a\nnix build .#pre\nnix build .#a",
		}, "a.sh:1"},
		{"check in another file", files{
			"flake.nix":  "{ outputs = { self, lib }: { checks.x86_64-linux = lib.foldl' (a: b: a // b) { } [ (import ./checks.nix { }) { } ]; }; }",
			"checks.nix": "{ }: {\n \"a.b|\" = 1; }",
			"a.sh":       "nix build '.#checks.x86_64-linux.\"a.b\"'\nnix build .#checks.x86_64-linux.a.b",
		}, "a.sh:1"},
		{"not an output", files{
			"flake.nix": other(" packages.x86_64-linux.web = 1; "),
			"lib.nix":   "{ we|b = 1; }",
			"a.sh":      "nix build .#web",
		}, ""},
		{"nested flake with the same name", files{
			"flake.nix":     flake,
			"sub/flake.nix": other(" packages.x86_64-linux.web = 1; "),
			"a.sh":          "nix build .#web",
			"sub/Makefile":  "a:\n\tnix build .#web",
			"Makefile":      "a:\n\tnix build .#web ./sub#web\n\tcd sub && nix build .#web\n\tcd gone && nix build .#web",
			"b.sh":          "cd \"$(dirname \"$0\")\"\nnix build .#web",
		}, "Makefile:2 b.sh:2"},
		{"nested flake without the name", files{
			"flake.nix":     flake,
			"sub/flake.nix": other(" packages.x86_64-linux.other = 1; "),
			"sub/a.sh":      "nix build .#web",
			"sub/Makefile":  "a:\n\tnix build .#web",
		}, "sub/a.sh:1"},
		{"nested flake that cannot be read", files{
			"flake.nix":     flake,
			"sub/flake.nix": "{ outputs = inputs: inputs.x.lib.make ./.; }",
			"a.sh":          "nix build .#web",
			"Makefile":      "a:\n\tnix build .#web",
		}, "Makefile:2"},
		{"directory of the workspace without a flake", files{
			"flake.nix":  flake,
			"sub/x.txt":  "",
			"Makefile":   "a:\n\tcd sub && nix build .#web\n\tnix build path:./sub#web",
			"sub/run.sh": "cd sub && nix build .#web\ncd / && nix build .#web",
		}, "Makefile:2 sub/run.sh:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, root, uri, line, character := usesWorkspace(t, tc.files)
			if got := places(t, root, requestReferences(t, handler, uri, line, character, false)); got != tc.want {
				t.Errorf("uses: %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHasWord(t *testing.T) {
	for content, want := range map[string]bool{
		"web": true, ".#web": true, "'.#web'": true, ".#a.web^out": true, "${1:-web}": true, ".#website web\\n": true,
		"": false, "website": false, "cobweb": false, "web-ui": false, "my_web": false, "web2": false,
	} {
		if got := hasWord([]byte(content), "web"); got != want {
			t.Errorf("%q: %v", content, got)
		}
	}
}

// An attribute can have an empty name.
func TestReferencesOfEmptyName(t *testing.T) {
	handler, _, uri, line, character := usesWorkspace(t, map[string]string{
		"flake.nix": "{ outputs = { self }: { packages.x86_64-linux.\"|\" = 1; }; }",
		"a.nix":     "a",
		"a.sh":      "a",
	})
	requestReferences(t, handler, uri, line, character, false)
	hasName([]byte("a"), "")
	hasWord([]byte("a"), "")
}

func TestOutputReferencesInTextRange(t *testing.T) {
	handler, _, uri, line, character := usesWorkspace(t, map[string]string{
		"flake.nix": "{ outputs = { self }: { packages.x86_64-linux.we|b = 1; }; }",
		"a.sh":      "echo 😀; nix build .#web.src",
	})
	got := requestReferences(t, handler, uri, line, character, false)
	if len(got) != 1 || got[0].Range.Start.Character != 21 || got[0].Range.End.Character != 24 {
		t.Errorf("got %+v", got)
	}
}

func TestOutputReferencesInTextFollowGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	const use = "nix build .#web"
	files := map[string]string{
		"p/flake.nix":                 "{ outputs = { self }: { packages.x86_64-linux.we|b = 1; }; }",
		"p/a.sh":                      use,
		"p/new.sh":                    use,
		"p/ignored.sh":                use,
		"p/out/x.sh":                  use,
		"p/node_modules/x.sh":         use,
		"p/big.sh":                    use + "\n" + strings.Repeat("#", maxText),
		"p/.gitignore":                "ignored.sh\nout\n",
		"p/.github/workflows/ci.yml":  "jobs:\n  a:\n    steps:\n      - run: nix build .#web\n",
		"p/.github/workflows/top.yml": "jobs:\n  a:\n    steps:\n      - run: nix build ./p#web\n",
		"above.sh":                    use,
	}
	root := t.TempDir()
	for name, content := range files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), strings.Replace(content, "|", "", 1))
	}
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", "p/flake.nix", "p/a.sh", "p/.gitignore", "p/.github")
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	initWorkspace(t, handler, filepath.Join(root, "p"))
	uri, line, character := openAt(t, handler, root, filepath.FromSlash("p/flake.nix"), files["p/flake.nix"])
	got := places(t, root, requestReferences(t, handler, uri, line, character, false))
	if want := "p/.github/workflows/ci.yml:4 p/a.sh:1 p/new.sh:1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
