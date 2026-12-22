package fetchers

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// at runs At on src at the mark ^, which is removed.
func at(t *testing.T, src string) (Fetch, *syntax.Tree, bool) {
	t.Helper()
	offset := strings.Index(src, "^")
	if offset < 0 {
		t.Fatalf("no mark in %s", src)
	}
	tree, err := syntax.Parse([]byte(src[:offset] + src[offset+1:]))
	if err != nil {
		t.Fatal(err)
	}
	fetch, ok := At(tree, scopes.Analyze(tree), tree.PositionAt(offset))
	return fetch, tree, ok
}

func describe(f Fetch) string {
	s := fmt.Sprintf("%s %s", [...]string{"file", "unpack", "git"}[f.Method], f.URL)
	if f.Ref != "" {
		s += " " + f.Ref
	}
	if f.Submodules {
		s += " +submodules"
	}
	return s
}

const (
	h   = ` hash = "` + inSRI + `"; `
	rev = "0123456789abcdef0123456789abcdef01234567"
)

func TestFetchers(t *testing.T) {
	const gh = "unpack https://github.com/o/r/archive/"
	for _, tc := range []struct{ name, src, want string }{
		{"fetchurl", `{ fetchurl }: fetchurl { url = "https://e.org/a.tar.gz";^` + h + `}`, "file https://e.org/a.tar.gz"},
		{"on the name", `{ pkgs }: pkgs.fetch^url { url = "https://e.org/a";` + h + `}`, "file https://e.org/a"},
		{"with", `with import <nixpkgs> { }; fetchurl { url = "http://e.org/a";^` + h + `}`, "file http://e.org/a"},
		{"inherit from", `{ pkgs }: let inherit (pkgs) fetchurl; in fetchurl { url = "https://e.org/a";^` + h + `}`, "file https://e.org/a"},
		{"urls", `{ fetchurl }: fetchurl { urls = [ "https://e.org/a" "https://f.org/a" ];^` + h + `}`, "file https://e.org/a"},
		{"ignored arguments", `{ fetchurl }: fetchurl { name = f 1; meta.x = 1; passthru = y; url = "https://e.org/a";^` + h + `}`, "file https://e.org/a"},
		{"defaults spelled out", `{ fetchurl }: fetchurl { executable = false; postFetch = ""; url = "https://e.org/a";^` + h + `}`, "file https://e.org/a"},
		{"builtins.fetchurl", `builtins.fetchurl { url = "https://e.org/a"; sha256 = "^"; }`, "file https://e.org/a"},
		{"builtins.fetchTarball", `builtins.fetchTarball { url = "https://e.org/a.tar.gz"; sha256 = "^"; }`, "unpack https://e.org/a.tar.gz"},
		{"fetchTarball", `fetchTarball { url = "https://e.org/a.tar.gz"; sha256 = "^"; }`, "unpack https://e.org/a.tar.gz"},
		{"fetchzip", `{ fetchzip }: fetchzip { url = "https://e.org/a.zip"; stripRoot = true;^` + h + `}`, "unpack https://e.org/a.zip"},

		{"GitHub rev", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1";^` + h + `}`, gh + "v1.tar.gz"},
		{"GitHub tag", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; tag = "v1";^` + h + `}`, gh + "refs/tags/v1.tar.gz"},
		{"GitHub plain", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1"; fetchSubmodules = false; leaveDotGit = false; deepClone = false; sparseCheckout = [ ];^` + h + `}`, gh + "v1.tar.gz"},
		{"GitHub host", `{ fetchFromGitHub }: fetchFromGitHub { githubBase = "git.e.org"; owner = "o"; repo = "r"; rev = "v1";^` + h + `}`, "unpack https://git.e.org/o/r/archive/v1.tar.gz"},
		{"GitLab", `{ fetchFromGitLab }: fetchFromGitLab { group = "g"; owner = "o.x"; repo = "r"; tag = "v1+2";^` + h + `}`, "unpack https://gitlab.com/api/v4/projects/g%2Fo%2Ex%2Fr/repository/archive.tar.gz?sha=refs%2Ftags%2Fv1%2B2"},
		{"GitLab host", `{ fetchFromGitLab }: fetchFromGitLab { domain = "gl.e.org"; owner = "o"; repo = "r"; rev = "v1";^` + h + `}`, "unpack https://gl.e.org/api/v4/projects/o%2Fr/repository/archive.tar.gz?sha=v1"},
		{"Codeberg", `{ fetchFromCodeberg }: fetchFromCodeberg { owner = "o"; repo = "r"; tag = "v1";^` + h + `}`, "unpack https://codeberg.org/o/r/archive/refs/tags/v1.tar.gz"},
		{"Gitea", `{ fetchFromGitea }: fetchFromGitea { domain = "g.e.org"; owner = "o"; repo = "r"; rev = "v1";^` + h + `}`, "unpack https://g.e.org/o/r/archive/v1.tar.gz"},
		{"Sourcehut", `{ fetchFromSourcehut }: fetchFromSourcehut { owner = "~o"; repo = "r"; tag = "v1";^` + h + `}`, "unpack https://git.sr.ht/~o/r/archive/v1.tar.gz"},
		{"fetchgit", `{ fetchgit }: fetchgit { url = "https://e.org/r.git"; rev = "` + rev + `";^` + h + `}`, "git https://e.org/r.git " + rev + " +submodules"},
		{"fetchgit tag", `{ fetchgit }: fetchgit { url = "https://e.org/r"; tag = "v1"; fetchSubmodules = false;^` + h + `}`, "git https://e.org/r refs/tags/v1"},

		{"let", `{ fetchurl }: let v = "1"; u = "https://e.org/${v}"; in fetchurl { url = u + "/a";^` + h + `}`, "file https://e.org/1/a"},
		{"inherit", `{ fetchFromGitHub }: let owner = "o"; rev = "v1"; in fetchFromGitHub { inherit owner rev; repo = "r";^` + h + `}`, gh + "v1.tar.gz"},
		{"rec", `{ fetchurl, m }: m.mkDerivation rec { version = "2"; src = fetchurl { url = "https://e.org/${version}";^` + h + `}; }`, "file https://e.org/2"},
		{"finalAttrs", `{ fetchFromGitHub, m }: m.mkDerivation (finalAttrs: { pname = "r"; version = "2"; src = fetchFromGitHub { owner = "o"; repo = finalAttrs.pname; tag = "v${finalAttrs.version}";^` + h + `}; })`, gh + "refs/tags/v2.tar.gz"},
		{"inherit from finalAttrs", `{ fetchFromGitHub, buildGoModule }: buildGoModule (f: { rev = "2"; src = fetchFromGitHub { owner = "o"; repo = "r"; inherit (f) rev;^` + h + `}; })`, gh + "2.tar.gz"},
		{"let set", `{ fetchurl }: let a = { v = "1"; }; in fetchurl { url = "https://e.org/${a.v}";^` + h + `}`, "file https://e.org/1"},
		{"escapes", `{ fetchurl }: fetchurl { url = "https://e.org/\a";^` + h + `}`, "file https://e.org/a"},

		{"parameter", `{ fetchurl, v }: fetchurl { url = "https://e.org/${v}";^` + h + `}`, ""},
		{"parameter default", `{ fetchurl, v ? "1" }: fetchurl { url = "https://e.org/${v}";^` + h + `}`, ""},
		{"from with", `{ fetchurl, x }: with x; fetchurl { url = "https://e.org/${v}";^` + h + `}`, ""},
		{"function call", `{ fetchurl, lib }: fetchurl { url = lib.head [ "https://e.org" ];^` + h + `}`, ""},
		{"recursion", `{ fetchurl }: let a = "${b}"; b = "${a}"; in fetchurl { url = a;^` + h + `}`, ""},
		{"growing string", `{ fetchurl }: let a = "https://e.org/"; b = a + a + a + a; c = b + b + b + b; d = c + c + c + c; e = d + d + d + d; f = e + e + e + e; in fetchurl { url = f;^` + h + `}`, ""},
		{"finalAttrs of another function", `{ fetchurl, g }: g (f: { v = "1"; src = fetchurl { url = "https://e.org/${f.v}";^` + h + `}; })`, ""},
		{"finalAttrs with update", `{ fetchurl, mkDerivation }: mkDerivation (f: { v = "1"; src = fetchurl { url = "https://e.org/${f.v}";^` + h + `}; } // x)`, ""},
		{"computed attribute", `{ fetchurl }: fetchurl { ${x} = 1; url = "https://e.org/a";^` + h + `}`, ""},
		{"unknown argument", `{ fetchurl }: fetchurl { curlOpts = "-L"; url = "https://e.org/a";^` + h + `}`, ""},
		{"executable", `{ fetchurl }: fetchurl { executable = true; url = "https://e.org/a";^` + h + `}`, ""},
		{"computed option", `{ fetchurl }: let false = 1; in fetchurl { executable = false; url = "https://e.org/a";^` + h + `}`, ""},
		{"stripRoot", `{ fetchzip }: fetchzip { url = "https://e.org/a.zip"; stripRoot = false;^` + h + `}`, ""},
		{"submodules", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1"; fetchSubmodules = true;^` + h + `}`, ""},
		{"leaveDotGit", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1"; leaveDotGit = true;^` + h + `}`, ""},
		{"sparse", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1"; sparseCheckout = [ "a" ];^` + h + `}`, ""},
		{"rev and tag", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r"; rev = "v1"; tag = "v1";^` + h + `}`, ""},
		{"no rev", `{ fetchFromGitHub }: fetchFromGitHub { owner = "o"; repo = "r";^` + h + `}`, ""},
		{"Mercurial", `{ fetchFromSourcehut }: fetchFromSourcehut { vc = "hg"; owner = "~o"; repo = "r"; rev = "v1";^` + h + `}`, ""},
		{"fetchgit branch", `{ fetchgit }: fetchgit { url = "https://e.org/r"; rev = "main";^` + h + `}`, ""},
		{"fetchgit sha512", `{ fetchgit }: fetchgit { url = "https://e.org/r"; tag = "v1"; hash = "sha512-^"; }`, ""},
		{"own fetchurl", `let fetchurl = x: x; in fetchurl { url = "https://e.org/a";^` + h + `}`, ""},
		{"another set", `{ craneLib }: craneLib.fetchurl { url = "https://e.org/a";^` + h + `}`, ""},
		{"no hash", `{ fetchurl }: fetchurl { url = "https://e.org/a";^ }`, ""},
		{"two hashes", `{ fetchurl }: fetchurl { url = "https://e.org/a"; sha256 = "";^` + h + `}`, ""},
		{"sha1", `{ fetchurl }: fetchurl { url = "https://e.org/a"; sha1 = "^"; }`, ""},
		{"sha1 as hash", `{ fetchurl }: fetchurl { url = "https://e.org/a"; hash = "^sha1-x"; }`, ""},
		{"hash from a variable", `{ fetchurl }: let x = ""; in fetchurl { url = "https://e.org/a"; hash = ^x; }`, ""},
		{"builtins with hash", `builtins.fetchurl { url = "https://e.org/a";^` + h + `}`, ""},
		{"syntax error", `{ fetchurl }: fetchurl { url = "https://e.org/a"; x = ;^` + h + `}`, ""},
		{"outside", `{ fetchurl }: { a =^ 1; b = fetchurl { url = "https://e.org/a";` + h + `}; }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if fetch, _, ok := at(t, tc.src); ok {
				got = describe(fetch)
			}
			if got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestUnsafeAddresses(t *testing.T) {
	for _, url := range []string{
		"file:///etc/passwd", "ssh://e.org/a", "ftp://e.org/a", "mirror://gnu/a", "ext::sh -c x", "-o/tmp/x", "--help",
		"/etc/passwd", "https://", "https:///a", "https://user:pw@e.org/a", "https://user@e.org/a", "https://-x.org/a",
		"https://e.org/a b", "https://e.org/a\\nb", "https://e.org/\\\"", "https://e.org/#x", "https://e.org/é", "HTTPS+x://e.org/", "",
	} {
		for _, call := range []string{
			`fetchurl { url = "` + url + `";^` + h + `}`,
			`fetchzip { url = "` + url + `";^` + h + `}`,
			`fetchgit { url = "` + url + `"; tag = "v1";^` + h + `}`,
		} {
			if fetch, _, ok := at(t, `{ fetchurl, fetchzip, fetchgit }: `+call); ok {
				t.Errorf("%s: offered %s", call, fetch.URL)
			}
		}
	}
	for _, args := range []string{
		`owner = "-o"; repo = "r"; rev = "v1";`, `owner = "../o"; repo = "r"; rev = "v1";`, `owner = "o/p"; repo = "r"; rev = "v1";`,
		`owner = "o"; repo = ".."; rev = "v1";`, `owner = "o"; repo = "r"; rev = "-x";`, `owner = "o"; repo = "r"; rev = "a/../../b";`,
		`owner = "o"; repo = "r"; rev = "a?b";`, `owner = "o"; repo = "r"; rev = "a#b";`, `owner = "o"; repo = "r"; rev = "a%2e";`,
		`owner = "o"; repo = "r"; rev = "";`, `owner = ""; repo = "r"; rev = "v1";`, `owner = "o"; repo = "r"; tag = "a b";`,
		`githubBase = "u@e.org"; owner = "o"; repo = "r"; rev = "v1";`, `githubBase = "e.org/x"; owner = "o"; repo = "r"; rev = "v1";`,
	} {
		if fetch, _, ok := at(t, `{ fetchFromGitHub }: fetchFromGitHub { `+args+`^`+h+`}`); ok {
			t.Errorf("%s: offered %s", args, fetch.URL)
		}
	}
	for _, url := range []string{"https://e.org/r?x=1", "https://e.org/r&ref=x"} {
		if fetch, _, ok := at(t, `{ fetchgit }: fetchgit { url = "`+url+`"; tag = "v1";^`+h+`}`); ok {
			t.Errorf("offered %s", fetch.URL)
		}
	}
}

func TestHashIsKeptInItsForm(t *testing.T) {
	digest, _ := ParseDigest(SHA256, inSRI)
	for _, tc := range []struct{ old, want string }{
		{`hash = "sha256-old";`, `hash = "` + inSRI + `";`},
		{`hash = "";`, `hash = "` + inSRI + `";`},
		{`hash = lib.fakeHash;`, `hash = "` + inSRI + `";`},
		{`hash = "sha256:` + strings.Repeat("0", 52) + `";`, `hash = "sha256:` + inNix32 + `";`},
		{`sha256 = "` + strings.Repeat("0", 52) + `";`, `sha256 = "` + inNix32 + `";`},
		{`sha256 = "` + strings.Repeat("0", 64) + `";`, `sha256 = "` + inBase16 + `";`},
		{`sha256 = "sha256-` + strings.Repeat("A", 43) + `=";`, `sha256 = "` + inSRI + `";`},
		{`sha256 = "";`, `sha256 = "` + inNix32 + `";`},
		{`sha256 = lib.fakeSha256;`, `sha256 = "` + inNix32 + `";`},
	} {
		head, tail := `{ fetchurl, lib }: fetchurl { url = "https://e.org/a"; `, ` }`
		fetch, tree, ok := at(t, head+"^"+tc.old+tail)
		if !ok {
			t.Errorf("%s: not offered", tc.old)
			continue
		}
		text, ok := fetch.Hash.Replacement(digest)
		if !ok {
			t.Errorf("%s: no replacement", tc.old)
		}
		src := string(tree.Content())
		got := src[:tree.OffsetAt(fetch.Hash.Range.Start)] + text + src[tree.OffsetAt(fetch.Hash.Range.End):]
		if want := head + tc.want + tail; got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	for _, old := range []string{`sha512 = "";`, `hash = "sha512-x";`, `hash = lib.fakeSha512;`} {
		fetch, _, ok := at(t, `{ fetchurl, lib }: fetchurl { url = "https://e.org/a"; ^`+old+` }`)
		if !ok || fetch.Hash.Algo != SHA512 {
			t.Errorf("%s: %+v, %v", old, fetch.Hash, ok)
		}
	}
}

func TestBuildHashes(t *testing.T) {
	for src, want := range map[string]string{
		`{ vendorHash = "^sha256-x"; }`:        "vendorHash",
		`{ cargo^Hash = lib.fakeHash; }`:       "cargoHash",
		`{ npmDepsHash = "";^ }`:               "npmDepsHash",
		`{ vendorHash = ^null; }`:              "",
		`{ vendorHash = f ^"x"; }`:             "",
		`{ a.vendorHash = "^"; }`:              "",
		`{ hash = "^"; }`:                      "",
		`{ vendorHash = "sha256-x"; a = ^1; }`: "",
	} {
		offset := strings.Index(src, "^")
		tree, err := syntax.Parse([]byte(src[:offset] + src[offset+1:]))
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := BuildHashAt(tree, tree.PositionAt(offset)); got.Attr != want {
			t.Errorf("%s: got %q, want %q", src, got.Attr, want)
		}
	}
}
