package eval

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// projects are the smallest packages with one dependency each. SOURCE stands for
// a flake reference of nixpkgs.
var projects = map[string]string{
	"flake.nix": `{
  inputs.nixpkgs.url = "SOURCE";
  outputs = { self, nixpkgs }: let
    systems = [ "x86_64-linux" "aarch64-linux" "aarch64-darwin" ];
    each = f: builtins.listToAttrs (map (name: { inherit name; value = f nixpkgs.legacyPackages.${name}; }) systems);
  in {
    packages = each (pkgs: {
      a-throws = throw "not for this system";
      a-broken = {}.nope;
      go = pkgs.callPackage ./goapp/package.nix { };
      bumped = pkgs.callPackage ./bumped.nix { };
      rust = pkgs.callPackage ./rust/package.nix { };
      inline = pkgs.buildNpmPackage {
        pname = "npm-app";
        version = "1";
        src = ./npm;
        npmDepsHash = "HASH";
      };
    });
  };
}
`,
	"goapp/package.nix": `{ buildGoModule }:
buildGoModule rec {
  pname = "go-app";
  version = "1";
  src = ./.;
  vendorHash = "HASH";
}
`,
	"goapp/go.mod":  "module example.org/app\n\ngo 1.21\n\nrequire github.com/google/uuid v1.6.0\n",
	"goapp/go.sum":  "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n",
	"goapp/main.go": "package main\n\nimport \"github.com/google/uuid\"\n\nfunc main() { println(uuid.New().String()) }\n",
	"bumped.nix": `{ buildGoModule, fetchFromGitHub }:
buildGoModule rec {
  pname = "bumped";
  version = "1.6.0";
  src = fetchFromGitHub {
    owner = "google";
    repo = "uuid";
    rev = "v${version}";
    hash = "UUID";
  };
  vendorHash = "HASH";
}
`,
	"rust/package.nix": `{ rustPlatform }:
rustPlatform.buildRustPackage (finalAttrs: {
  pname = "rust-app";
  version = "1.0.0";
  src = ./.;
  cargoHash = "HASH";
})
`,
	"rust/Cargo.toml": "[package]\nname = \"rust-app\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nitoa = \"1\"\n",
	"rust/Cargo.lock": `version = 3

[[package]]
name = "itoa"
version = "1.0.11"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "49f1f14873335454500d59611f1cf4a4b0f786f9ac11f4312a78e4cf2566695b"

[[package]]
name = "rust-app"
version = "1.0.0"
dependencies = [
 "itoa",
]
`,
	"rust/src/main.rs": "fn main() { println!(\"{}\", itoa::Buffer::new().format(1)); }\n",
	"npm/package.json": `{"name":"npm-app","version":"1.0.0","dependencies":{"is-number":"7.0.0"}}`,
	"npm/package-lock.json": `{"name":"npm-app","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{
"":{"name":"npm-app","version":"1.0.0","dependencies":{"is-number":"7.0.0"}},
"node_modules/is-number":{"version":"7.0.0","resolved":"https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
"integrity":"sha512-41Cifkg6e8TylSpdtTpeLVMqvSBEVzTttHvERD741+pnZ8ANv0004MRL43QKPDlK9cGvNp6NZWZUBlbGXYxxng==","engines":{"node":">=0.12.0"}}}}`,
}

// uuidHash is the source of version 1.6.0 of bumped.nix.
const uuidHash = "sha256-VWl9sqUzdOuhW0KzQlv0gwwUQClYkmZwSydHG2sALYw="

// staleHash is well formed but belongs to nothing.
const staleHash = "sha256-gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="

// markOf is where the attribute name is written in text.
func markOf(t *testing.T, text, name string) Mark {
	t.Helper()
	for i, line := range strings.Split(text, "\n") {
		if at := strings.Index(line, name+" = "); at >= 0 {
			return Mark{Name: name, Line: i + 1, Column: at + 1}
		}
	}
	t.Fatalf("no %s", name)
	return Mark{}
}

// TestRealBuildHash downloads a dependency for each of the three builders, with the
// nixpkgs that this repository uses.
func TestRealBuildHash(t *testing.T) {
	t.Parallel()
	nix, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("no nix")
	}
	if testing.Short() {
		t.Skip("downloads packages")
	}
	lock, err := os.ReadFile(filepath.Join("..", "..", "flake.lock"))
	if err != nil {
		t.Skip(err)
	}
	var locked struct {
		Nodes map[string]struct {
			Locked struct{ Owner, Repo, Rev string }
		}
	}
	if err := json.Unmarshal(lock, &locked); err != nil {
		t.Fatal(err)
	}
	pkgs := locked.Nodes["nixpkgs"].Locked
	source := "github:" + pkgs.Owner + "/" + pkgs.Repo + "/" + pkgs.Rev

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for name, text := range projects {
		text = strings.NewReplacer("SOURCE", source, "HASH", staleHash, "UUID", uuidHash).Replace(text)
		texts[name] = text
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command(nix, "--extra-experimental-features", "nix-command flakes", "flake", "lock", "path:"+root)
	command.WaitDelay = time.Second
	if out, err := command.CombinedOutput(); err != nil {
		t.Skipf("nix cannot get nixpkgs here: %v\n%s", err, out)
	}
	e := New(Config{Nix: nix, Root: root, DataDir: t.TempDir(), Memory: 4 << 30, Timeout: 3 * time.Minute, Idle: time.Minute})
	t.Cleanup(e.Close)

	ask := func(attr, file string) ([]byte, error) {
		return e.BuildHash(t.Context(), HashQuery{
			Attr: attr, Written: staleHash, Known: true, File: filepath.Join(root, file),
			Marks: []Mark{markOf(t, texts[file], "version")},
		})
	}
	for _, test := range []struct{ attr, file, want string }{
		{"vendorHash", "goapp/package.nix", "sha256-mGKxBRU5TPgdmiSx0DHEd0Ys8gsVD/YdBfbDdSVpC3U="},
		{"cargoHash", "rust/package.nix", "sha256-AmT9xS70gxCvJ0FkiGqNDSetWYEZOPpH+yIYBgWKXCo="},
		{"npmDepsHash", "flake.nix", "sha256-Li/6olzuOQZfQcn2yPgk8niUyP17YCjTRbgjAjznNh4="},
	} {
		began := time.Now()
		got, err := ask(test.attr, test.file)
		if err != nil {
			t.Errorf("%s: %v", test.attr, err)
			continue
		}
		if hash := "sha256-" + base64.StdEncoding.EncodeToString(got); hash != test.want {
			t.Errorf("%s = %s, want %s", test.attr, hash, test.want)
		}
		t.Logf("%s took %v", test.attr, time.Since(began).Round(time.Millisecond))
	}

	// The first call leaves the source in the store, under a hash that the second
	// version does not have.
	if _, err := ask("vendorHash", "bumped.nix"); err == nil || strings.Contains(err.Error(), "source") {
		t.Fatalf("a package without dependencies gave %v", err)
	}
	text := strings.Replace(texts["bumped.nix"], "1.6.0", "1.5.0", 1)
	if err := os.WriteFile(filepath.Join(root, "bumped.nix"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	e.Refresh(t.Context())
	if _, err := ask("vendorHash", "bumped.nix"); err == nil || !strings.Contains(err.Error(), "Update the source hash first") {
		t.Errorf("an old source hash gave %v", err)
	}
}
