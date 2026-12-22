package imports_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const refsSource = `{ pkgs, n, ... }:
{
  imports = [ ./a.nix (../b.nix) <nixpkgs> ./x/${n}.nix ];
  p = pkgs.callPackage (./pkg) { };
  q = import ./q.nix;
  # import ./comment.nix
  s = "${import ./string.nix}";
  src = ./src;
}`

func parse(t *testing.T, content string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func literals(refs []imports.Ref) string {
	var out []string
	for _, ref := range refs {
		out = append(out, ref.Literal)
	}
	return strings.Join(out, " ")
}

func TestRefs(t *testing.T) {
	refs := imports.Refs(parse(t, refsSource))
	if got, want := literals(refs), "./a.nix ../b.nix ./pkg ./q.nix"; got != want {
		t.Fatalf("Refs() = %q, want %q", got, want)
	}
	if start := refs[0].Range.Start; start.Line != 2 || start.Character != len("  imports = [ ") {
		t.Fatalf("range start = %+v", start)
	}
	if refs := imports.Refs(nil); refs != nil {
		t.Fatalf("Refs(nil) = %v", refs)
	}
}

func TestAllRefs(t *testing.T) {
	got := literals(imports.AllRefs(parse(t, refsSource)))
	if want := "./a.nix ../b.nix ./pkg ./q.nix ./src"; got != want {
		t.Fatalf("AllRefs() = %q, want %q", got, want)
	}
}

// Nix follows a source file that is itself a symlink and resolves its imports
// from the real file's directory. It does not resolve symlinked directories on
// the way to the source.
func TestRefsThroughSymlinks(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"shared/deep/mod.nix", "shared/deep/near.nix", "shared/up.nix", "up.nix"} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("import ./near.nix"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"file.nix": "shared/deep/mod.nix", "dir": "shared/deep"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	keeper := project.NewKeeper(nil)
	defer keeper.Close()

	for _, test := range []struct{ source, content, want string }{
		{"file.nix", "import ./near.nix", "shared/deep/near.nix"},
		{"file.nix", "import ../up.nix", "shared/up.nix"},
		{"dir/mod.nix", "import ./near.nix", "dir/near.nix"},
		{"dir/mod.nix", "import ../up.nix", "up.nix"},
	} {
		got := keeper.Resolve(filepath.Join(root, test.source), imports.Refs(parse(t, test.content)))
		if len(got) != 1 || got[0].Exists != imports.Present || got[0].Path != filepath.Join(root, test.want) {
			t.Errorf("%s: %s resolved to %+v, want %s", test.source, test.content, got, test.want)
		}
	}
}

// Diagnostics only warn on Missing and Untracked, so a target nobody could
// examine must be neither.
func TestUnknownNeverWarns(t *testing.T) {
	if os.Geteuid() <= 0 { // -1 on Windows, where chmod does not lock a directory
		t.Skip("chmod does not restrict this user")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	keeper := project.NewKeeper(nil)
	defer keeper.Close()

	got := keeper.Resolve(filepath.Join(root, "a.nix"), imports.Refs(parse(t, "import ./locked/x.nix")))
	if len(got) != 1 || got[0].Target.Exists != imports.ExistenceUnknown || got[0].Git != imports.GitUnknown {
		t.Fatalf("Resolve() = %+v, want unknown", got)
	}
}

func TestRefsThroughPipes(t *testing.T) {
	refs := imports.Refs(parse(t, "[ (./a.nix |> import) (pkgs.callPackage <| ./b.nix) (./c.nix |> f) ]"))
	if got, want := literals(refs), "./a.nix ./b.nix"; got != want {
		t.Fatalf("Refs() = %q, want %q", got, want)
	}
}

func TestRefOf(t *testing.T) {
	for src, want := range map[string]string{"./a.nix": "./a.nix", "(../b.nix)": "../b.nix", "/a.nix": "", "./${x}.nix": "", "a": ""} {
		ref, ok := imports.RefOf(parse(t, src).Body())
		if ref.Literal != want || ok != (want != "") {
			t.Errorf("RefOf(%s) = %q, %v, want %q", src, ref.Literal, ok, want)
		}
	}
}
