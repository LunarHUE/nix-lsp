package fetchers

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const someHash = "sha256-gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="

func TestLockedHashes(t *testing.T) {
	inSet := func(rest string) string {
		return `{ lib, buildGoModule, fetchFromGitHub, inputs, src0, ... }: buildGoModule (finalAttrs: { vendorHash = "` + someHash + `"; ` + rest + ` })`
	}
	for source, want := range map[string]string{
		// How the source is written. The first part is Src, the second Sub.
		inSet(`src = ./.;`):                 "vendorHash|./.|.",
		inSet(`src = (../x);`):              "vendorHash|../x|.",
		inSet(`src = ./sub/dir;`):           "vendorHash|./sub/dir|.",
		inSet(``):                           "",
		inSet(`src = src0;`):                "vendorHash||.",
		inSet(`src = lib.cleanSource ./.;`): "vendorHash||.",
		inSet(`src = lib.fileset.toSource { root = ./.; fileset = ./go.mod; };`):     "vendorHash||.",
		inSet(`src = let a = 1; in lib.cleanSourceWith { src = ./.; filter = a; };`): "vendorHash||.",
		inSet(`inherit (src0) src;`):                            "",
		inSet(`src = inputs.self;`):                             "vendorHash||.",
		inSet(`src = fetchFromGitHub { };`):                     "",
		inSet(`src = (lib.pkgs.fetchgit { });`):                 "",
		inSet(`src = builtins.fetchTarball "https://e.org/a";`): "",
		inSet(`src = lib.cleanSource (fetchFromGitHub { });`):   "",
		inSet(`src = let a = fetchFromGitHub { }; in a;`):       "",
		inSet(`src = inputs.tool;`):                             "",
		inSet(`src = ./${src0};`):                               "",
		inSet(`src = /srv/app;`):                                "",
		`{ fetchzip }: let src = fetchzip { }; in { inherit src; vendorHash = "` + someHash + `"; }`: "",
		`let src = ./app; in { inherit src; vendorHash = "` + someHash + `"; }`:                      "vendorHash|./app|.",
		`{ fetchzip }: rec { a = fetchzip { }; src = "${a}/x"; vendorHash = "` + someHash + `"; }`:   "",

		inSet(`src = ./.; modRoot = "backend";`):                           "vendorHash|./.|backend",
		inSet(`src = ./.; modRoot = "./";`):                                "vendorHash|./.|.",
		inSet(`src = ./.; modRoot = "./a/b/";`):                            "vendorHash|./.|a/b",
		inSet(`src = ./.; sourceRoot = "source/backend";`):                 "vendorHash|./.|backend",
		inSet(`src = ./.; sourceRoot = "source";`):                         "vendorHash|./.|.",
		inSet(`src = ./.; sourceRoot = "source/a"; modRoot = "b";`):        "vendorHash|./.|a/b",
		inSet(`src = lib.cleanSource ./.; modRoot = "backend";`):           "vendorHash||backend",
		inSet(`src = ./.; modRoot = "${src0}/a";`):                         "",
		inSet(`src = ./.; modRoot = src0;`):                                "",
		inSet(`src = ./.; inherit (src0) modRoot;`):                        "",
		inSet(`src = ./.; modRoot = "../b";`):                              "",
		inSet(`src = ./.; modRoot = "/b";`):                                "",
		inSet(`src = ./.; sourceRoot = "${finalAttrs.src.name}/backend";`): "",
		inSet(`src = ./.; sourceRoot = ".";`):                              "",

		// How the hash is written.
		`{ npmDepsHash = "` + someHash + `"; src = ./.; }`:            "npmDepsHash|./.|.",
		`rec { cargoHash = ("` + someHash + `"); src = ./.; }`:        "cargoHash|./.|.",
		`{ a }: a.overrideAttrs { vendorHash = "` + someHash + `"; }`: "",
		`{ vendorHash = null; }`:                                      "",
		`{ vendorHash = ""; }`:                                        "",
		`{ lib }: { vendorHash = lib.fakeHash; }`:                     "",
		`{ h }: { vendorHash = h; }`:                                  "",
		`{ h }: { vendorHash = "sha256-${h}"; }`:                      "",
		`{ h }: { inherit (h) vendorHash; }`:                          "",
		`{ vendorHash = "sha256-x"; }`:                                "",
		`{ a.vendorHash = "` + someHash + `"; }`:                      "",
		`{ hash = "` + someHash + `"; }`:                              "",
		`let vendorHash = "` + someHash + `"; in vendorHash`:          "",
		`{ a = { vendorHash = "` + someHash + `"; src = ./a; }; b = { cargoHash = "` + someHash + `"; src = ./b; }; }`: "vendorHash|./a|. cargoHash|./b|.",
	} {
		for _, source := range []string{source, strings.ReplaceAll(source, "; ", ";\r\n")} {
			tree, err := syntax.Parse([]byte(source))
			if err != nil || tree.Root().HasError() {
				t.Fatalf("%s: does not parse: %v", source, err)
			}
			var got []string
			for _, h := range LockedHashes(tree, scopes.Analyze(tree)) {
				got = append(got, fmt.Sprintf("%s|%s|%s", h.Attr, h.Src, h.Sub))
				if h.Text() != someHash {
					t.Errorf("%s: Text() = %q", source, h.Text())
				}
			}
			if got := strings.Join(got, " "); got != want {
				t.Errorf("%s:\ngot  %q\nwant %q", source, got, want)
			}
		}
	}
}
