package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// builtFiles are around the files that the tests below put paths together in.
var builtFiles = map[string]string{
	"tools/x/default.nix": "1",
	"tools/run.sh":        "true",
	"tools/notes.md":      "",
	"lib/a.nix":           "1",
	"top.nix":             "1",
}

func builtTester(t *testing.T, files map[string]string) *passedTester {
	t.Helper()
	all := map[string]string{}
	for _, from := range []map[string]string{builtFiles, files} {
		for name, text := range from {
			all[name] = text
		}
	}
	return newPassedTester(t, all)
}

// built returns what the hover, go to definition and the links say about the mark in the
// file called name. Each is a path below the root, or empty.
func (p *passedTester) built(name, marked string) (hover, definition, link string) {
	p.Helper()
	below := func(path string) string {
		if rel, err := filepath.Rel(p.root, path); err == nil {
			return filepath.ToSlash(rel)
		}
		return path
	}
	pos := p.find(name, marked)
	if text := p.hover(name, marked); strings.Contains(text, "resolves to `") {
		_, hover, _ = strings.Cut(text, "resolves to `")
		hover, _, _ = strings.Cut(hover, "`")
		if hover = below(hover); strings.Contains(text, "does not exist") {
			hover += " missing"
		}
	}
	prefix := strings.TrimSuffix(p.uri("x"), "x")
	if at := requestDefinition(p.T, p.handler, p.uri(name), pos.Line, pos.Character); at != nil {
		definition = strings.TrimPrefix(at.URI, prefix)
	}
	result, err := p.handler.Handle(context.Background(), lsp.MethodTextDocumentDocumentLink, mustJSON(p.T, map[string]any{"textDocument": map[string]any{"uri": p.uri(name)}}))
	if err != nil {
		p.Fatal(err)
	}
	for _, l := range result.([]DocumentLink) {
		at := protocolPosition{Line: pos.Line, Character: pos.Character}
		if l.Range.Start.Line == at.Line && l.Range.Start.Character <= at.Character && at.Character <= l.Range.End.Character {
			link = strings.TrimPrefix(l.Target, prefix)
		}
	}
	return hover, definition, link
}

func TestBuiltPath(t *testing.T) {
	const run, x = "tools/run.sh", "tools/x/default.nix"
	for _, tc := range []struct {
		name, src   string
		hover, file string // file is for the definition and the link
	}{
		{"literal", `./. + "/tools/ru▮n.sh"`, run, run},
		{"a literal with names", `./tools + "/ru▮n.sh"`, run, run},
		{"upwards", `./tools/x + "/../ru▮n.sh"`, run, run},
		{"a folder", `./. + "/tool▮s"`, "tools", ""},
		{"a folder with a file", `./. + "/tools/▮x"`, x, x},
		{"a local name", `let root = ./.; in root + "/tools/ru▮n.sh"`, run, run},
		{"a name for a name", `let root = ./.; tools = root + "/tools"; in tools + "/ru▮n.sh"`, run, run},
		{"a set", `let dirs = { tools = ./tools; }; in dirs.tools + "/ru▮n.sh"`, run, run},
		{"inherit", `let dirs = { tools = ./tools; }; inherit (dirs) tools; in tools + "/ru▮n.sh"`, run, run},
		{"parens", `let root = ./.; in (root) + ("/tools/ru▮n.sh")`, run, run},
		{"the start of a chain", `./. + "/too▮ls" + "/run.sh"`, "tools", ""},
		{"the end of a chain", `./. + "/tools" + "/ru▮n.sh"`, run, run},
		{"a folder of computed names", `x: ./. + "/tool▮s/" + x`, "tools", ""},
		{"missing", `./. + "/tools/ab▮sent.sh"`, "tools/absent.sh missing", ""},
		{"interpolation", `"${./.}/tools/ru▮n.sh"`, run, run},
		{"interpolation of a name", `let root = ./.; in "${root}/tools/ru▮n.sh"`, run, run},
		{"interpolation of a sum", `"${./. + "/tools"}/ru▮n.sh"`, run, run},
		{"inside a command", `let root = ./.; in "sh ${root}/tools/ru▮n.sh --all"`, run, run},
		{"inside a script", "let root = ./.; in ''\n  sh ${root}/tools/ru▮n.sh --all\n''", run, run},

		{"an unfinished name", `x: ./. + "/tool▮s" + x`, "", ""},
		{"an unfinished name in a string", `x: "${./.}/tool▮s${x}"`, "", ""},
		{"a string with a value", `x: ./. + "/tool▮s/${x}"`, "", ""},
		{"a pattern", `"${./.}/tool▮s*/run.sh"`, "", ""},
		{"out of a copy", `"${./tools/x}/../ru▮n.sh"`, "", ""},
		{"no slash", `./. + "tool▮s"`, "", ""},
		{"a runtime string", `let dir = "/run"; in "${dir}/tool▮s"`, "", ""},
		{"a package", `{ pkgs }: "${pkgs.hello}/tool▮s"`, "", ""},
		{"nothing known", `dir: dir + "/tool▮s"`, "", ""},
		{"a shadowed name", `let root = ./.; in root: root + "/tool▮s"`, "", ""},
		{"a condition", `c: (if c then ./. else ./tools) + "/tool▮s"`, "", ""},
		{"a default", `{ s }: (s.root or ./.) + "/tool▮s"`, "", ""},
		{"on the right of a sum", `"/tool▮s" + ./.`, "", ""},
		{"another operator", `./. ++ "/tool▮s"`, "", ""},
		{"plain text", `"./tool▮s/run.sh"`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := builtTester(t, map[string]string{"asks.nix": strings.Replace(tc.src, cursorMark, "", 1)})
			hover, definition, link := p.built("asks.nix", tc.src)
			if hover != tc.hover || definition != tc.file || link != tc.file {
				t.Errorf("%s\ngot %q, %q, %q, want %q, %q", tc.src, hover, definition, link, tc.hover, tc.file)
			}
		})
	}
}

func TestPassedPath(t *testing.T) {
	const asks = `{ root, ... }: root + "/ru▮n.sh"`
	deep := map[string]string{"nix/asks.nix": asks}
	for _, tc := range []struct {
		name  string
		files map[string]string
		known bool
	}{
		{"import", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }"}, true},
		{"the folder of the caller counts", map[string]string{"lib/b.nix": "import ../nix/asks.nix { root = ../tools; }"}, true},
		{"a sum", map[string]string{"a.nix": `let top = ./.; in import ./nix/asks.nix { root = top + "/tools"; }`}, true},
		{"two callers", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }", "lib/b.nix": "import ../nix/asks.nix { root = ../lib/../tools; }"}, true},
		{"callPackage", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }"}, true},
		{"through a file", map[string]string{"a.nix": "import ./b.nix { root = ./tools; }", "b.nix": "{ root }: import ./nix/asks.nix { inherit root; }"}, true},
		{"through a set", map[string]string{"a.nix": "import ./b.nix { ctx = { root = ./tools; }; }", "b.nix": "{ ctx }: import ./nix/asks.nix ctx"}, true},
		{"from the flake", map[string]string{"flake.nix": "{ outputs = { self }: import ./nix/asks.nix { root = ./tools; }; }"}, true},

		{"callers disagree", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }", "b.nix": "import ./nix/asks.nix { root = ./lib; }"}, false},
		{"the same text elsewhere", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }", "lib/b.nix": "import ../nix/asks.nix { root = ./tools; }"}, false},
		{"a string", map[string]string{"a.nix": `import ./nix/asks.nix { root = "/tools"; }`}, false},
		{"a path and a value", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }", "b.nix": "x: import ./nix/asks.nix { root = x; }"}, false},
		{"no caller", nil, false},
		{"named in a set of sources", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ lib, root }: lib.fileset.unions [ (root + "/nix/asks.nix") "${root}/nix/asks.nix" ]`}, true},
		{"named for a check", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root }: builtins.pathExists (root + "/nix/asks.nix")`}, true},
		{"another override", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }",
			"b.nix": "{ x }: let other = { a = 1; }; root = 1; in [ (x.override other) (x.override (old: { a = old.root; })) x.override.__functionArgs ]"}, true},
		{"an override with what a caller passes", map[string]string{"a.nix": "{ pkgs }: [ (pkgs.callPackage ./nix/asks.nix { root = ./tools; }) (import ./b.nix { root = 1; more = { a = 1; }; }) ]",
			"b.nix": "{ x, root, more }: x.override more"}, true},
		{"a file beside it that lists the folder for itself", map[string]string{"nix/a.nix": "import ./asks.nix { root = ../tools; }",
			"nix/asks.nix": `{ root, ... }: [ (root + "/run.sh") (map (n: import (./. + "/${n}")) (builtins.readDir ./.)) ]`}, true},

		{"an override with a name that a caller passes", map[string]string{"a.nix": "{ pkgs }: [ (pkgs.callPackage ./nix/asks.nix { root = ./tools; }) (import ./b.nix { root = 1; more = { root = 1; }; }) ]",
			"b.nix": "{ x, root, more }: x.override more"}, false},
		{"the name in a text", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ owners }: { a = owners."nix/asks.nix" == "nix/asks.nix"; }`}, true},
		{"computed names elsewhere", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root, n }: [ (import (root + "/lib/${n}.nix")) (import (./lib + "/${n}.nix")) "nix/${n}" (root + "/nix/${n}.json") (import (./. + "/${n}")) ]`}, true},

		{"a computed name in the folder", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root, n }: import (root + "/nix/${n}.nix")`}, false},
		{"a computed name in a string", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root, n }: import "${root}/nix/${n}"`}, false},
		{"a computed folder", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root, n }: import (root + "/${n}/asks.nix")`}, false},
		{"a computed name after a literal", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"nix/b.nix": `{ load }: map (n: load (./. + "/${n}.nix")) [ "asks" ]`}, false},
		{"a value after a literal", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ load }: map (n: load (./nix + n)) [ "/asks.nix" ]`}, false},
		{"a file name for an unknown folder", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ load, dir }: map (n: load (dir + "/${n}")) [ "asks.nix" ]`}, false},
		{"a value with a folder in it", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ load }: map (n: load (./. + "/${n}")) [ "nix/asks.nix" ]`}, false},
		{"a list of files to load", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ load, root }: map load [ (root + "/nix/asks.nix") ]`}, false},
		{"an optional module", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ lib, root }: { imports = lib.optional true (root + "/nix/asks.nix"); }`}, false},
		{"in a set", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }",
			"b.nix": `{ root }: { file = root + "/nix/asks.nix"; }`}, false},
		{"an override", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }",
			"b.nix": "{ x }: x.override { root = 1; }"}, false},
		{"an override with a local set", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }",
			"b.nix": "{ x }: let other = { root = 1; }; in x.override other"}, false},
		{"an override with a function", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }",
			"b.nix": "{ x }: x.override (old: { root = 1; })"}, false},
		{"an override that nobody knows", map[string]string{"a.nix": "{ pkgs }: pkgs.callPackage ./nix/asks.nix { root = ./tools; }",
			"b.nix": "{ x, root, more }: x.override more"}, false},
		{"a list of the folder", map[string]string{"a.nix": "import ./nix/asks.nix { root = ./tools; }", "b.nix": "builtins.readDir ./nix"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"nix/asks.nix": strings.Replace(deep["nix/asks.nix"], cursorMark, "", 1)}
			for name, text := range tc.files {
				files[name] = text
			}
			want := ""
			if tc.known {
				want = "tools/run.sh"
			}
			hover, definition, link := builtTester(t, files).built("nix/asks.nix", "\"/ru"+cursorMark+"n.sh\"")
			if hover != want || definition != want || link != want {
				t.Errorf("got %q, %q, %q, want %q", hover, definition, link, want)
			}
		})
	}
}

func TestBuiltPathCompletion(t *testing.T) {
	p := builtTester(t, map[string]string{"calls.nix": "import ./lib/asks.nix { root = ./.; }", "lib/asks.nix": "{ root }: 1"})
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{`{ root }: root + "/▮"`, []string{"calls.nix", "lib", "tools", "top.nix"}},
		{`{ root }: root + "/to▮"`, []string{"tools", "top.nix"}},
		{`{ root }: root + "/tools/r▮"`, []string{"run.sh"}},
		{`{ root }: root + "/tools" + "/r▮"`, []string{"run.sh"}},
		{`{ root }: "${root}/tools/▮"`, []string{"notes.md", "run.sh", "x"}},
		{`{ root }: "sh ${root}/tools/r▮ --all"`, []string{"run.sh"}},
		{`{ root }: ../. + "/tools/n▮"`, []string{"notes.md"}},
		{`{ root }: x: x + "/to▮"`, nil},
		{`{ root }: root + "to▮"`, nil},
		{`{ root }: "/to▮"`, nil},
	} {
		at := strings.Index(tc.src, cursorMark)
		src := strings.Replace(tc.src, cursorMark, "", 1)
		openDocument(t, p.handler, p.uri("lib/asks.nix"), src)
		got := listLabels(requestCompletionList(t, p.handler, p.uri("lib/asks.nix"), 0, at))
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.src, got, tc.want)
		}
	}
}

// A file that appears makes the path good without any change to the code.
func TestBuiltPathFollowsDisk(t *testing.T) {
	p := builtTester(t, map[string]string{"asks.nix": `./. + "/tools/new.sh"`})
	if hover, _, _ := p.built("asks.nix", "/tools/ne▮w.sh"); hover != "tools/new.sh missing" {
		t.Errorf("before: %q", hover)
	}
	if err := os.WriteFile(filepath.Join(p.root, "tools", "new.sh"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if hover, at, _ := p.built("asks.nix", "/tools/ne▮w.sh"); hover != "tools/new.sh" || at != hover {
		t.Errorf("after: %q, %q", hover, at)
	}
}
