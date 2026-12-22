package nixpkgs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/testkit/fifo"
)

func open(t *testing.T, root string) *Source {
	t.Helper()
	s, ok := Open(root)
	if !ok {
		t.Fatalf("%s is not recognised as nixpkgs", root)
	}
	return s
}

// show renders an answer as "file:line: text at the range", or "file" for a whole
// file, or "" for none.
func show(t *testing.T, s *Source, file string, r syntax.Range, ok bool) string {
	t.Helper()
	if !ok {
		return ""
	}
	rel, err := filepath.Rel(s.root, file)
	if err != nil || !filepath.IsLocal(rel) {
		t.Fatalf("%s is outside %s", file, s.root)
	}
	rel = filepath.ToSlash(rel)
	if r == (syntax.Range{}) {
		return rel
	}
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Split(string(src), "\n")[r.Start.Line]
	return rel + ": " + strings.TrimSpace(line[r.Start.Character:])
}

func TestPackage(t *testing.T) {
	s := open(t, "testdata/nixpkgs")
	const all, aliases = "pkgs/top-level/all-packages.nix", "pkgs/top-level/aliases.nix"
	const builders, images = "pkgs/build-support/trivial-builders/default.nix", "pkgs/build-support/imagetools/default.nix"
	for attr, want := range map[string]string{
		"hello":                      "pkgs/by-name/he/hello/package.nix",
		"x":                          "pkgs/by-name/x/x/package.nix",
		"tool":                       "pkgs/tools/tool/default.nix",
		"single":                     "pkgs/tools/single.nix",
		"quoted-name":                "pkgs/tools/tool/default.nix",
		"wrapped":                    all + ": wrapped = tool.override {",
		"member":                     all + ": member = (callPackage ../tools/tool { }).member;",
		"gone":                       all + ": gone = callPackage ../tools/gone { };",
		"outside":                    all + ": outside = callPackage ../../../outside { };",
		"second":                     all + ": second;",
		"third":                      all + ": third;",
		"dotted":                     all + ": dotted.name = 1;",
		"oldTool":                    aliases + ": oldTool = tool; # Added 2020-01-01",
		"olderTool":                  aliases + ": olderTool = throw \"'olderTool' has been removed\";",
		"python3Packages.requests":   "pkgs/development/python-modules/requests/default.nix",
		"python3.pkgs.requests":      "pkgs/development/python-modules/requests/default.nix",
		"python312Packages.Requests": "pkgs/top-level/python-aliases.nix: Requests = requests;",
		"python3Packages.setuptools": "pkgs/top-level/python-packages.nix: setuptools = null;",
		"themes.blue":                "pkgs/sets/themes/blue.nix",
		"themes.red":                 "pkgs/sets/themes/default.nix: red = \"red\";",
		"runCommand":                 builders + ": runCommand = name: env: runCommandCC name env;",
		"writeText":                  builders + ": writeText = name: text: runCommand name { inherit text; } \"\";",
		"callPackage":                "pkgs/top-level/splice.nix: callPackage = pkgs.newScope { };",
		"imageTools":                 images,
		"imageTools.buildImage":      images + `: buildImage = lib.makeOverridable (args: runCommand "image" { } "");`,
		"imageTools.pull":            images + ": pull = args: args;",
		"imageTools.hidden":          "",
		"imageTools.lib":             "",
		"prefix":                     "",
		"nested":                     "",
		"decoy":                      "",
		"commented":                  "",
		"mapAliases":                 "",
		"tool.pname":                 "",
		"hello.pname":                "",
		"python3Packages.a.b":        "",
		"..":                         "",
		"":                           "",
	} {
		file, r, ok := s.Package(strings.Split(attr, "."))
		if got := show(t, s, file, r, ok); got != want {
			t.Errorf("%s = %q, want %q", attr, got, want)
		}
	}
	if _, _, ok := s.Package(nil); ok {
		t.Error("an empty path has an answer")
	}
	if _, _, ok := s.Package([]string{"../he/hello"}); ok {
		t.Error("a name with a slash has an answer")
	}
}

func TestLibrary(t *testing.T) {
	s := open(t, "testdata/nixpkgs")
	for attr, want := range map[string]string{
		"strings":                "lib/strings.nix",
		"licenses":               "lib/licenses/default.nix",
		"concat":                 "lib/strings.nix: concat = a: b: a + b;",
		"strings.concat":         "lib/strings.nix: concat = a: b: a + b;",
		"modules.concat":         "lib/strings.nix: concat = a: b: a + b;",
		"or":                     `lib/strings.nix: "or" = a: b: a || b;`,
		"viaLet":                 "lib/strings.nix: viaLet = x: x;",
		"strings.upper.inner":    "lib/strings.nix: inner = 1;",
		"mkIf":                   "lib/modules.nix: mkIf = condition: content: { inherit condition content; };",
		"mkRenamed":              "lib/modules.nix: mkRenamed = 1;",
		"licenses.mit":           "lib/licenses/licenses.nix: mit = { free = true; }; }",
		"licenses.AND":           "lib/licenses/default.nix: AND = 1; };",
		"systems.parse":          "lib/systems/default.nix: parse = import ./parse.nix { inherit lib; };",
		"systems.parse.mkSystem": "lib/systems/parse.nix: mkSystem = x: x; }",
		"mkSystem":               "lib/systems/parse.nix: mkSystem = x: x; }",
		"loop":                   "lib/default.nix: loop = 1;",
		// Nix itself defines these, so the trail ends at the inherit.
		"head":    "lib/default.nix: head;",
		"length":  "lib/strings.nix: length;",
		"missing": "lib/default.nix: missing;",
		"selfish": "lib/default.nix: selfish;",

		"strings.nothing": "",
		"nothing":         "",
		"loop.more":       "",

		"nixosSystem": "flake.nix: nixosSystem = args: import ./nixos/lib/eval-config.nix args;",
		"mkFlakeOnly": "",
	} {
		file, r, ok := s.Library(strings.Split(attr, "."))
		if got := show(t, s, file, r, ok); got != want {
			t.Errorf("lib.%s = %q, want %q", attr, got, want)
		}
	}
	if _, _, ok := s.Library(nil); ok {
		t.Error("an empty path has an answer")
	}
}

func TestOption(t *testing.T) {
	s := open(t, "testdata/nixpkgs")
	const web = "nixos/modules/services/web.nix"
	for loc, want := range map[string]string{
		"services.web.enable":                  web + `: enable = lib.mkEnableOption "web";`,
		"services.web.port":                    web + ": port = lib.mkOption { };",
		"services.web.package":                 web + `: options.services.web.package = lib.mkPackageOption { } "web" { };`,
		"services.web.hosts.<name>.ssl.enable": web + ": options.ssl.enable = lib.mkOption { };",
		"services.web.hosts.<name>.port":       web + ": options.port = lib.mkOption { };",
		"services.web.hosts.<name>.root":       web + ": root = lib.mkOption { };",
		"services.web.generated":               web,
		"services.web.ssl.enable":              web,
	} {
		file, r, ok := s.Option(strings.Split(loc, "."), []string{web})
		if got := show(t, s, file, r, ok); got != want {
			t.Errorf("%s = %q, want %q", loc, got, want)
		}
	}
	// The module that only adds to an option comes first in the data.
	const addition = "nixos/modules/services/addition.nix"
	for loc, want := range map[string]string{
		"services.web.port":  web + ": port = lib.mkOption { };",
		"services.web.extra": addition + ": options.services.web.extra = lib.mkOption { type = lib.types.str; };",
	} {
		file, r, ok := s.Option(strings.Split(loc, "."), []string{addition, web})
		if got := show(t, s, file, r, ok); got != want {
			t.Errorf("%s of two modules = %q, want %q", loc, got, want)
		}
	}
	for _, declarations := range [][]string{nil, {"nixos/modules/gone.nix"}, {"https://example.org/x.nix"}, {"/etc/passwd"}, {"../nixpkgs_test.go"}} {
		if file, _, ok := s.Option([]string{"a"}, declarations); ok {
			t.Errorf("declarations %q lead to %s", declarations, file)
		}
	}
}

// TestUnsafeFiles checks that a tree cannot lead out of itself or make a read
// block.
func TestUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/nixpkgs")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.nix")
	if err := os.WriteFile(outside, []byte("{ }"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "pkgs/tools/single.nix")
	place := map[string]func(file string) error{
		"escape": func(file string) error { return os.Symlink(outside, file) },
		"linked": func(file string) error { return os.Symlink(inside, file) },
		"fifo":   func(file string) error { fifo.Make(t, file); return nil },
		"folder": func(file string) error { return os.Mkdir(file, 0o700) },
		"huge": func(file string) error {
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(file, maxFile+1)
		},
	}
	if runtime.GOOS == "windows" {
		delete(place, "fifo") // it has none
	}
	for name, create := range place {
		dir := filepath.Join(root, "pkgs/by-name", name[:2], name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := create(filepath.Join(dir, "package.nix")); err != nil {
			t.Fatal(err)
		}
	}
	// The tree itself may be reached through a link.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	s := open(t, link)
	for name := range place {
		file, r, ok := s.Package([]string{name})
		want := ""
		if name == "linked" {
			want = "pkgs/tools/single.nix"
		}
		if got := show(t, s, file, r, ok); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestOpenRejects(t *testing.T) {
	for _, root := range []string{"", "testdata/gone", "testdata", "testdata/nixpkgs/lib", "nixpkgs.go"} {
		if _, ok := Open(root); ok {
			t.Errorf("Open(%q) succeeded", root)
		}
	}
}

func TestBrokenLists(t *testing.T) {
	for _, src := range []string{"", "{", "}", "in ; )", "{ inherit", "{ inherit; }", "{ inherit (a; }", "{ ; }", "{ = 1; }", `{ "a = 1; }`, "{ ${x} = 1; }", "let in let", "{ a; }", "{ a = ; }", "{ inherit (x) ${y} z; }"} {
		for _, e := range mainSet([]byte(src)) {
			e.defines([]byte(src), "a")
			called(e.value([]byte(src)))
		}
	}
}

// The paths come from `nix path-info --json`, the first one for the nixpkgs in
// this repository's flake.lock.
func TestStorePath(t *testing.T) {
	for _, tc := range []struct{ hash, name, want string }{
		{"sha256-oPXCU/SSUokcGaJREHibG1CBX3+s/W7orDWQOZDsEeQ=", "source", "/nix/store/w8w3fia26p35xays42lixahnzigsl8dv-source"},
		{"sha256-l0KFg5HjrsfsO/JpG+r7fRrqm12kzFHyUHqHCVpMMbI=", "source", "/nix/store/01x5k4nlxcpyd85nnr0b9gm89rm8ff4x-source"},
		{"sha256-2aEszhgDEvO9YWF8jhw6GdSIDhhbJf3DqhdGOwzGyOo=", "source", "/nix/store/zy6a8dbvllbkignnapqc2qfrlsdam61h-source"},
		{"", "source", ""},
		{"sha256-", "source", ""},
		{"sha256-AAAA", "source", ""},
		{"sha512-oPXCU/SSUokcGaJREHibG1CBX3+s/W7orDWQOZDsEeQ=", "source", ""},
		{"sha256-oPXCU/SSUokcGaJREHibG1CBX3+s/W7orDWQOZDsEeQ=", "", ""},
		{"sha256-oPXCU/SSUokcGaJREHibG1CBX3+s/W7orDWQOZDsEeQ=", "../source", ""},
	} {
		got, ok := StorePath(tc.hash, tc.name)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("StorePath(%q, %q) = %q, %v, want %q", tc.hash, tc.name, got, ok, tc.want)
		}
	}
}
