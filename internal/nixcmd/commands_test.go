package nixcmd_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd/nixcmdtest"
)

const (
	nix32  = "0hynd4rbkbplxzl2a8wb3r8z0h17z2alhhdsam78g3vgzpzg0d43"
	sri    = "sha256-gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="
	commit = "0123456789abcdef0123456789abcdef01234567"
)

func line(c nixcmd.Command) string {
	return strings.Join(append(append(append([]string(nil), c.Env...), "cd "+c.Dir+";", c.Name), c.Args...), " ")
}

func fetch(method fetchers.Method, url, ref string) fetchers.Fetch {
	return fetchers.Fetch{Method: method, URL: url, Ref: ref, Hash: fetchers.HashField{Algo: fetchers.SHA256}}
}

func TestCommands(t *testing.T) {
	workspace := t.TempDir()
	flakes := "GIT_TERMINAL_PROMPT=0 cd " + workspace + "; nix --extra-experimental-features nix-command --extra-experimental-features flakes flake "
	sha512 := fetch(fetchers.File, "https://e.org/a", "")
	sha512.Hash.Algo = fetchers.SHA512
	for _, tc := range []struct {
		want string
		make func() (nixcmd.Command, error)
	}{
		{flakes + "update --no-accept-flake-config -- nixpkgs", func() (nixcmd.Command, error) { return nixcmd.UpdateInput(workspace, "nixpkgs", true) }},
		{flakes + "lock --no-accept-flake-config --update-input nixpkgs", func() (nixcmd.Command, error) { return nixcmd.UpdateInput(workspace, "nixpkgs", false) }},
		{flakes + "update --no-accept-flake-config", func() (nixcmd.Command, error) { return nixcmd.UpdateInputs(workspace) }},
		{"cd /; nix-prefetch-url --print-path --name source --type sha256 -- https://e.org/a", func() (nixcmd.Command, error) { return nixcmd.Prefetch(fetch(fetchers.File, "https://e.org/a", "")) }},
		{"cd /; nix-prefetch-url --print-path --name source --type sha512 -- https://e.org/a", func() (nixcmd.Command, error) { return nixcmd.Prefetch(sha512) }},
		{"cd /; nix-prefetch-url --print-path --name source --type sha256 --unpack -- https://e.org/a", func() (nixcmd.Command, error) { return nixcmd.Prefetch(fetch(fetchers.Unpack, "https://e.org/a", "")) }},
		{"GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=http:https cd /; nix --extra-experimental-features nix-command --extra-experimental-features flakes flake prefetch --json -- git+https://e.org/r?rev=" + commit + "&shallow=1",
			func() (nixcmd.Command, error) { return nixcmd.Prefetch(fetch(fetchers.Git, "https://e.org/r", commit)) }},
		{"GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=http:https cd /; nix --extra-experimental-features nix-command --extra-experimental-features flakes flake prefetch --json -- git+https://e.org/r?ref=refs/tags/v1&shallow=1",
			func() (nixcmd.Command, error) {
				return nixcmd.Prefetch(fetch(fetchers.Git, "https://e.org/r", "refs/tags/v1"))
			}},
	} {
		c, err := tc.make()
		if got := line(c); err != nil || got != tc.want {
			t.Errorf("got  %s, %v\nwant %s", got, err, tc.want)
		}
	}
	for _, name := range []string{"", "-x", "--impure", "a b", "a/b", "github:x/y", ".", "a;b"} {
		for _, byName := range []bool{true, false} {
			if c, err := nixcmd.UpdateInput(workspace, name, byName); err == nil {
				t.Errorf("%q gave %s", name, line(c))
			}
		}
	}
	for _, dir := range []string{"", "w", "./w"} {
		if _, err := nixcmd.UpdateInputs(dir); err == nil {
			t.Errorf("accepted the directory %q", dir)
		}
	}
	for _, f := range []fetchers.Fetch{
		{}, fetch(fetchers.File, "file:///etc/passwd", ""), fetch(fetchers.File, "-x", ""), fetch(fetchers.Unpack, "ssh://e.org/a", ""),
		fetch(fetchers.Git, "https://e.org/r", ""), fetch(fetchers.Git, "https://e.org/r", "main"),
		fetch(fetchers.Git, "https://e.org/r?x", commit), fetch(fetchers.Git, "ext::sh", commit), fetch(fetchers.Git, "https://e.org/r", "refs/a&b=c"),
	} {
		if c, err := nixcmd.Prefetch(f); err == nil {
			t.Errorf("%+v gave %s", f, line(c))
		}
	}
}

func TestHash(t *testing.T) {
	write := func(name, content string) string {
		dir := t.TempDir()
		if name != "" {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	plain := write("", "")
	single := filepath.Join(write("a", "x"), "a")
	git := fetch(fetchers.Git, "https://e.org/r", commit)
	withSubmodules := git
	withSubmodules.Submodules = true
	asJSON := func(path string) string {
		out, _ := json.Marshal(map[string]string{"hash": sri, "storePath": path})
		return string(out)
	}
	for _, tc := range []struct {
		name, stdout string
		fetch        fetchers.Fetch
		wantErr      string
	}{
		{"file", nix32 + "\n" + single + "\n", fetch(fetchers.File, "https://e.org/a", ""), ""},
		{"archive", nix32 + "\n" + plain + "\n", fetch(fetchers.Unpack, "https://e.org/a", ""), ""},
		{"archive of one file", nix32 + "\n" + single + "\n", fetch(fetchers.Unpack, "https://e.org/a", ""), "single file"},
		{"garbage", "hello\n" + plain + "\n", fetch(fetchers.File, "https://e.org/a", ""), "did not print a hash"},
		{"nothing", "", fetch(fetchers.File, "https://e.org/a", ""), "did not print a hash"},
		{"git", asJSON(plain), git, ""},
		{"git without modules", asJSON(plain), withSubmodules, ""},
		{"git with modules", asJSON(write(".gitmodules", "")), withSubmodules, "submodules"},
		{"modules left out", asJSON(write(".gitmodules", "")), git, ""},
		{"git attributes", asJSON(write(".gitattributes", "*.bat eol=crlf\n")), git, ".gitattributes"},
		{"harmless attributes", asJSON(write(".gitattributes", "* text=auto\n")), git, ""},
		{"git garbage", "{", git, "did not print a hash"},
		{"git without a path", `{"hash":"` + sri + `"}`, git, "did not print a hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &nixcmdtest.Runner{Reply: func(context.Context, nixcmd.Command) (string, error) { return tc.stdout, nil }}
			digest, err := nixcmd.Hash(t.Context(), runner, tc.fetch)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("got %v, want an error about %s", err, tc.wantErr)
				}
				return
			}
			if want := "8334f0fefd6f8f874e55ba414895f82740f0511e8b2325e8eff4aeb93269d643"; err != nil || hex.EncodeToString(digest) != want {
				t.Errorf("got %x, %v", digest, err)
			}
		})
	}
	runner := &nixcmdtest.Runner{}
	if _, err := nixcmd.Hash(t.Context(), runner, fetch(fetchers.File, "file:///x", "")); err == nil || len(runner.Runs()) > 0 {
		t.Errorf("ran %v, %v", runner.Runs(), err)
	}
}

// TestRealNix downloads from a server in this process with the installed Nix.
func TestRealNix(t *testing.T) {
	if _, err := exec.LookPath("nix-prefetch-url"); err != nil {
		t.Skip("no nix-prefetch-url")
	}
	var archive bytes.Buffer
	zip := gzip.NewWriter(&archive)
	files := tar.NewWriter(zip)
	for _, name := range []string{"top/a", "top/b"} {
		if err := files.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 2}); err != nil {
			t.Fatal(err)
		}
		files.Write([]byte("x\n"))
	}
	files.Close()
	zip.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/a.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(archive.Bytes())
	}))
	defer server.Close()
	// A store of its own keeps the test out of the real one. Nix refuses a linked one.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // the store is read-only
		filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				err = os.Chmod(path, 0o755)
			}
			return err
		})
	})
	for name, dir := range map[string]string{"NIX_STORE_DIR": "store", "NIX_DATA_DIR": "share", "NIX_LOG_DIR": "log", "NIX_STATE_DIR": "state", "XDG_CACHE_HOME": "cache", "HOME": "home"} {
		t.Setenv(name, filepath.Join(root, dir))
	}
	t.Setenv("NIX_REMOTE", "")
	for _, method := range []fetchers.Method{fetchers.File, fetchers.Unpack} {
		digest, err := nixcmd.Hash(t.Context(), nixcmd.Exec{}, fetch(method, server.URL+"/a.tar.gz", ""))
		if err != nil || len(digest) != 32 {
			t.Errorf("method %d: got %x, %v", method, digest, err)
		}
	}
	_, err = nixcmd.Hash(t.Context(), nixcmd.Exec{}, fetch(fetchers.File, server.URL+"/gone", ""))
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("got %v, want a 404", err)
	}
}

func TestShellCheck(t *testing.T) {
	c := nixcmd.ShellCheck("/bin/shellcheck", "echo $x")
	if c.Name != "/bin/shellcheck" || c.Stdin != "echo $x" || c.Dir != "/" || c.Found != 1 {
		t.Errorf("got %+v", c)
	}
	if !slices.Contains(c.Args, "--norc") || slices.Contains(c.Args, "-x") || c.Args[len(c.Args)-1] != "-" {
		t.Errorf("got %q", c.Args)
	}
	if !slices.Contains(c.Env, "SHELLCHECK_OPTS=") {
		t.Errorf("got %q", c.Env)
	}
}
