package flakeref

import (
	"fmt"
	"runtime/debug"
	"strings"
	"testing"
)

// show writes a ref as `kind place names`, where the place is a directory below the
// top of the repository, or `?` and a directory if nobody knows where it starts.
func show(content string, r Ref) string {
	kinds := map[Kind]string{
		Any: "any", Package: "package", Shell: "shell", App: "app", Template: "template",
		NixOS: "nixos", Darwin: "darwin", Home: "home", Literal: "literal",
	}
	place := r.Dir
	if !r.Sure {
		place = strings.TrimSuffix("?/"+place, "/.")
	}
	var names []string
	for i, name := range r.Names {
		if got := strings.Trim(content[r.Ranges[i].Start:r.Ranges[i].End], `"\`); got != name && name != AnySystem {
			names = append(names, fmt.Sprintf("%s(%s)", name, got))
			continue
		}
		names = append(names, name)
	}
	s := kinds[r.Kind] + " " + place + " " + strings.Join(names, " ")
	if r.System != "" {
		s += " for " + r.System
	}
	if r.Absolute {
		s += " absolute"
	}
	if r.Exact {
		s += " exact"
	}
	return s
}

func check(t *testing.T, path, content string, want ...string) {
	t.Helper()
	var got []string
	for _, r := range Read(path, []byte(content)) {
		got = append(got, show(content, r))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n%s\ngot:\n\t%s\nwant:\n\t%s", path, content, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

func TestShellCommands(t *testing.T) {
	for script, want := range map[string]string{
		"nix build .#web":                                                       "package ? web",
		"nix build '.#web' \".#docs\"":                                          "package ? web|package ? docs",
		"go=(nix develop .#pins --command go)\n\"${go[@]}\" .#a":                "shell ? pins",
		"a=(.#web -L); a+=(.#docs)":                                             "any ? web|any ? docs",
		"nix build .#web^dev .#web.src":                                         "package ? web|package ? web src",
		"nix run .#web -- .#arg":                                                "app ? web",
		"nix develop .#ci --command nix build .#a":                              "shell ? ci|package ? a",
		"nix develop .#ci -c bash -c 'nix build .#a && nix run .#b'":            "shell ? ci|package ? a|app ? b",
		"nix develop .#ci --command bash -s \"$x\" <<'EOF'\nnix build .#a\nEOF": "shell ? ci|package ? a",
		"nix shell .#rclone nixpkgs#jq -c rclone .#x":                           "package ? rclone",
		"nix --extra-experimental-features 'nix-command flakes' build .#web":    "package ? web",
		"nix build -L --out-link \"$gcroot/ci\" .#ci-tools --cores 0":           "package ? ci-tools",
		"nix build --system aarch64-linux .#web":                                "package ? web for aarch64-linux",
		"nix eval --raw .#web.drvPath":                                          "package ? web drvPath",
		"nix eval .#.lib.x":                                                     "package ? lib x absolute",
		"nix build .#checks.x86_64-linux.a":                                     "package ? checks x86_64-linux a",
		"nix build .#checks.x86_64-linux.\\\"a.b\\\"":                           `package ? checks x86_64-linux a.b`,
		"nix build '.#checks.x86_64-linux.\"a.b\"'":                             `package ? checks x86_64-linux a.b`,
		"nix build \".#checks.$system.a\"":                                      "package ? checks ${system} a",
		"nix build \".#checks.x86_64-linux.$check\"":                            "package ? checks x86_64-linux",
		"nix build .#$name .#a-$name .#$name-a .#a${name}":                      "",
		"nix build .#web.$name":                                                 "package ? web",
		"nix build .#{a,b} .#a* .#<name>":                                       "",
		"nix build path:.#web":                                                  "package ? web exact",
		"nix build ./sub#web":                                                   "package ?/sub web",
		"nix build ../sub#web /abs#web ~/x#web":                                 "",
		"nix build nixpkgs#jq github:x/y#name sub/dir#a self#a":                 "",
		"nix build -f . web .#web":                                              "",
		"nix flake check .#web; nix flake show .#web":                           "",
		"nix flake init -t .#go":                                                "template ? go",
		"nix flake new --template .#go dir":                                     "template ? go",
		"sudo nixos-rebuild switch --flake .#my.host":                           "nixos ? my.host",
		"nixos-rebuild switch --flake=.#host":                                   "nixos ? host",
		"darwin-rebuild switch --flake .#mac":                                   "darwin ? mac",
		"home-manager switch --flake '.#me@host'":                               "home ? me@host",
		"nix run nixpkgs#nixos-rebuild -- switch --flake .#host":                "nixos ? host",
		"nix run nixpkgs#nixos-anywhere -- --flake .#host root@1.2.3.4":         "nixos ? host",
		"nix-fast-build --flake .#checks.x86_64-linux":                          "literal ? checks x86_64-linux",
		"time retry 3 nix build .#web":                                          "package ? web",
		"X=1 /run/current-system/sw/bin/nix build .#web":                        "package ? web",
		"nom build .#web":                                                       "package ? web",
		"out=$(nix build .#web --print-out-paths)/bin":                          "package ? web",
		"echo \"$(nix eval .#web)\" `nix eval .#b`":                             "package ? web|package ? b",
		"diff <(nix eval .#web) x":                                              "package ? web",
		"if ! nix shell .#a -c true; then nix run .#b; fi":                      "package ? a|app ? b",
		"for x in 1 2; do nix build .#web; done":                                "package ? web",
		"case $x in a|b) nix build .#web ;; (*) nix build .#c;; esac":           "package ? web|package ? c",
		"rc() { nix shell .#rclone -c rclone \"$@\"; }":                         "package ? rclone",
		"nix build \\\n  .#web \\\n  --no-link":                                 "package ? web",
		"ref=.#web":                                                             "any ? web",
		"refs=(\".#web\" .#docs)":                                               "any ? web|any ? docs",
		"build() { nix build \"$1\"; }; build .#web":                            "any ? web",
		"./scripts/x.sh .#web":                                                  "any ? web",
		// Not uses.
		"# nix build .#web":                           "",
		"nix build # .#web":                           "",
		"echo nix build .#web; printf '%s' .#web":     "",
		"echo \"building .#web\"":                     "",
		"grep -q .#web file; [[ $x == .#web ]]":       "",
		"grep -nE '(nix build|develop) .#web' file":   "",
		"ssh host nix build .#web":                    "",
		"docker run x nix build .#web":                "",
		"deploy .#web":                                "",
		"cat <<EOF\nnix build .#web\nEOF":             "",
		"cat > x.sh <<'EOF'\n$(nix build .#web)\nEOF": "",
		"cat <<EOF\n$(nix build .#web)\nEOF":          "package ? web",
		"color=#web; x=${y#web}; z=${#web}":           "",
		"nix build \"${names[@]/#/.#checks.a.}\"":     "",
		"nix build .#web 'unfinished":                 "",
	} {
		t.Run(script, func(t *testing.T) {
			var wants []string
			if want != "" {
				wants = strings.Split(want, "|")
			}
			check(t, "scripts/x.sh", script+"\n", wants...)
		})
	}
}

func TestShellPlaces(t *testing.T) {
	const web = "nix build .#web"
	for script, want := range map[string]string{
		"cd sub && " + web:                                               "package ?/sub web",
		"cd sub || exit 1\n" + web:                                       "package ?/sub web",
		"(cd sub && true)\n" + web:                                       "package ? web",
		"cd .. && " + web:                                                "",
		"cd /tmp\n" + web:                                                "",
		"cd \"$x\"\n" + web:                                              "",
		"cd\n" + web:                                                     "",
		"pushd sub; popd; " + web:                                        "",
		"test -f x && cd sub\n" + web:                                    "",
		"test -f x && cd sub && " + web:                                  "package ?/sub web",
		"if x; then cd sub; fi\n" + web:                                  "",
		"if x; then cd sub; else " + web + "; fi":                        "package ? web",
		"while x; do " + web + "; cd sub; done":                          "",
		"f() { cd /tmp; }\nf\n" + web:                                    "",
		"f() { cd /tmp; }\n" + web:                                       "package ? web",
		"f() { " + web + "; }\ncd /tmp\nf":                               "",
		"cd sub | true\n" + web:                                          "package ? web",
		"cd \"$(dirname \"$0\")/..\"\n" + web:                            "package . web",
		"cd \"$(git rev-parse --show-toplevel)\" && " + web:              "package . web",
		"root=$(git rev-parse --show-toplevel)\nnix build \"$root#web\"": "package . web",
		"root=\"$(cd \"$(dirname \"${BASH_SOURCE[0]}\")/..\" && pwd)\"\ncd /tmp\nnix build \"$root#web\"": "package . web",
		"here=$(dirname \"$0\")\nnix build \"path:$here/../sub#web\"":                                     "package sub web exact",
		"root=$(git rev-parse --show-toplevel)\nroot=/x\nnix build \"$root#web\"":                         "",
		"root=${1:-$(pwd)}\nnix build \"$root#web\"":                                                      "",
		"nix build \"$root#web\"":                                                 "",
		"read -r root\nroot=$PWD\nnix build \"$root#web\"":                        "",
		"for root in a b; do nix build \"$root#web\"; done":                       "",
		"nix build \"$PWD#web\" \"$(pwd)#docs\"":                                  "package ? web|package ? docs",
		"nix build \"$GITHUB_WORKSPACE#web\"":                                     "package . web",
		"nix --version; (cd \"$GITHUB_WORKSPACE\" && nix develop .#pins -c true)": "shell . pins",
	} {
		t.Run(script, func(t *testing.T) {
			var wants []string
			if want != "" {
				wants = strings.Split(want, "|")
			}
			check(t, "scripts/x.sh", script+"\n", wants...)
		})
	}
}

func TestFiles(t *testing.T) {
	const use = "nix build .#web\n"
	check(t, "bin/tool", "#!/usr/bin/env bash\n"+use, "package ? web")
	check(t, "bin/tool", "#!/usr/bin/env python3\n"+use)
	check(t, "bin/tool", use)
	check(t, "x.sh", "#!/usr/bin/env fish\n"+use)
	check(t, "x.sh", "nix build .#web\r\nnix build .#docs \\\r\n  .#c\r\n", "package ? web", "package ? docs", "package ? c")
	check(t, "x.txt", use)
	check(t, "sub/.envrc", "use flake .#dev\nuse flake\nuse flake ..#up\n", "shell sub dev", "shell . up")
}

func TestMake(t *testing.T) {
	check(t, "sub/Makefile", `IMAGE := .\#image
NAME = web # .#comment
.PHONY: all
all: dep
	@nix build .#web
	cd other && nix build .#other
	nix build .#$(NAME) .#checks.$(SYSTEM).a $(CURDIR)#here
	-for x in 1; do \
	  nix run .#app; \
	done
	# nix build .#comment
	root=$$(git rev-parse --show-toplevel); nix build "$$root#top"
ifdef X
	nix develop .#dev
endif
`,
		"any sub image", "package sub web", "package sub/other other", "package sub checks ${system} a", "package sub here",
		"app sub app", "package . top", "shell sub dev")
	check(t, "rules.mk", "a:\n\tnix build .#web\n", "package ? web")
}

func TestJust(t *testing.T) {
	check(t, "justfile", `set shell := ["bash", "-c"]
image := ".#image"
# nix build .#comment
build name="x": dep
    @nix build .#web .#{{name}}
    cd sub && nix build .#sub
    nix build {{justfile_directory()}}#here

script:
    #!/usr/bin/env bash
    cd sub
    nix build .#deep
py:
    #!/usr/bin/env python3
    nix build .#python
`, "any . image", "package . web", "package sub sub", "package . here", "package sub deep")
	check(t, "justfile", "[no-cd]\na:\n    nix build .#web\nb:\n    nix build .#b\n", "package ? web", "package . b")
	check(t, "justfile", "set shell := [\"nu\", \"-c\"]\na:\n    nix build .#web\n")
	check(t, "justfile", "set working-directory := \"x\"\na:\n    nix build .#web\n", "package ? web")
}

func TestWorkflow(t *testing.T) {
	check(t, ".github/workflows/ci.yml", `name: CI
on:
  workflow_dispatch:
    inputs:
      version:
        description: 'Before dispatching, build .#pre.a (it''s fast), or .#docs.'
env:
  REF: .#ref
jobs:
  a:
    strategy:
      matrix:
        x: [a, b]
        target:
          - .#m1
          - ".#m2"
    steps:
      # run: nix build .#comment
      - uses: actions/checkout@v4
      - name: Build .#named
        run: nix build .#web # .#comment
      - run: |
          echo "nix build .#echo"
          # nix build .#comment
          nix build .#test-${{ matrix.x }} \
            .#block "${{ github.workspace }}#here"
      - run: >-
          nix build
          .#folded
        env: { A: b }
      - working-directory: sub
        run: nix build .#sub
      - run: nix build .#after
        working-directory: ${{ matrix.x }}
      - shell: python
        run: |
          nix build .#python
      - shell: nix develop .#ci --command bash -e {0}
        run: nix build .#inside
      - uses: some/action@v1
        with:
          installable: .#with
          color: '#fff'
  b:
    defaults:
      run:
        working-directory: ./other
    steps:
      - run: nix build .#other
      - run: "nix build \".#quoted\""
      - run: 'nix build ''.#single'''
`,
		"any . pre a", "any . docs", "any . ref", "any . m1", "any . m2", "any . named",
		"package . web", "package . block", "package . here", "package . folded", "package sub sub",
		"shell . ci", "package . inside", "any . with", "package other other", "package other quoted", "package other single")

	job := func(checkout string) string {
		return "jobs:\n  a:\n    steps:\n      - uses: actions/checkout@v4\n" + checkout + "      - run: nix build .#web\n"
	}
	check(t, ".github/workflows/ci.yml", job("        with:\n          fetch-depth: 0\n"), "package . web")
	check(t, ".github/workflows/ci.yml", job("        with:\n          repository: x/y\n"))
	check(t, ".github/workflows/ci.yml", job("        with:\n          repository: ${{ github.repository }}\n"), "package . web")
	check(t, ".github/workflows/ci.yml", job("        with:\n          path: src\n"))
	check(t, ".github/workflows/ci.yml", job("        with: { path: src }\n"))
	check(t, ".github/workflows/ci.yml", job("      - uses: actions/checkout@v4\n        with:\n          repository: x/y\n          path: other\n"), "package . web")
	check(t, "sub/.github/actions/x/action.yml", "runs:\n  using: composite\n  steps:\n    - shell: bash\n      run: nix build .#web\n", "package sub web")
	check(t, "deploy/values.yaml", "run: nix build .#web\n")
}

func TestMarkdown(t *testing.T) {
	check(t, "docs/a.md", "# nix build .#heading\n"+
		"Use `nix build .#web`, or\n`nix run\n.#wrapped` or `.#bare` and [x](a.md#web) .#text `#fff`.\n"+
		"<!-- `nix build .#hidden` -->\n"+
		"```sh\n$ nix build .#fenced\nnix build .#output\n```\n"+
		"```bash\ncd sub\nnix build .#sub\n```\n"+
		"Then `nix build .#stays`.\n"+
		"## Next\n"+
		"~~~\nnix develop .#plain\n~~~\n"+
		"```nix\nnix build .#nix\n```\n"+
		"```yaml\nrun: nix build .#yaml\n```\n"+
		"- item\n\n  ```console\n  $ nix build .#item \\\n      .#more\n  ```\n",
		"package ? web", "app ? wrapped", "any ? bare", "package ? fenced", "package ?/sub sub",
		"package ?/sub stays", "shell ? plain", "package ? item", "package ? more")
}

func TestReadNeverPanics(t *testing.T) {
	whole := "x=(\"$(nix build .#a)\" <(b)) case $x in a) ${b#c} ;; esac <<'E' && { cd `x`; }\nnix $((1+2)) .#\"a\nE\n${{ a }} \\"
	for _, path := range []string{"a.sh", "Makefile", "justfile", ".github/workflows/a.yml", "a.md"} {
		for i := range whole {
			Read(path, []byte(whole[i:]))
			Read(path, []byte("a:\n\t"+whole[:i]))
			Read(path, []byte("a:\n  run: |\n   "+whole[:i]))
			Read(path, []byte("```sh\n"+whole[:i]))
		}
	}
}

// Recursion for each part of a long file could end the whole server.
func TestDeepNesting(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))
	for _, unit := range []string{"$(", "`", "(", "{ ", "\"$(", "${x:-", "if ", "f() { ", "case x in x) ", "$((", "<(", "- ", "[", "> ", "! ", "eval ", "bash -c \"", "$(shell ", "{{"} {
		for _, name := range []string{"a.sh", "Makefile", "justfile", ".github/workflows/a.yml", "a.md"} {
			content := "a: # .#a\n\t" + strings.Repeat(unit, 1<<18/len(unit))
			Read(name, []byte(content))
		}
	}
}

// A word uses a 0 for something unknown, so a file must not bring its own.
func TestReadZeroByte(t *testing.T) {
	for name, content := range map[string]string{
		"a.sh":                       "nix build .#a\x00b",
		"a.md":                       "`\x00.#a`",
		"Makefile":                   "A = x\x00.#a",
		".github/workflows/raw.yml":  "env:\n  A: x\x00.#a\n",
		".github/workflows/code.yml": "env:\n  A: \"\\0.#a\"\n  B: \"x\\x41.#a\"\n",
	} {
		if refs := Read(name, []byte(content)); len(refs) > 0 {
			t.Errorf("%s: got %v", name, refs)
		}
	}
}

// Steps that are not a list say nothing about the job.
func TestReadStepsInBraces(t *testing.T) {
	src := "jobs:\n  a:\n    steps: { run: nix build .#a }\n  b:\n    steps:\n      - run: nix build .#b\n"
	refs := Read(".github/workflows/a.yml", []byte(src))
	if len(refs) != 1 || refs[0].Names[0] != "b" {
		t.Errorf("got %v", refs)
	}
	src = "jobs:\n  a:\n    steps:\n      - {name: x\n        with:\n          key: y\n      - run: nix build .#a\n"
	if refs := Read(".github/workflows/a.yml", []byte(src)); len(refs) > 0 {
		t.Errorf("got %v", refs)
	}
}
