package server

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedTester asks about files that other files of a workspace call.
type passedTester struct{ *ownTester }

func newPassedTester(t *testing.T, files map[string]string) *passedTester {
	t.Helper()
	return &passedTester{newOwnTester(t, files)}
}

// find returns where the mark is in the file called name, which has the text around it.
// The file is as the server sees it.
func (p *passedTester) find(name, marked string) syntax.Position {
	p.Helper()
	before, after, _ := strings.Cut(marked, cursorMark)
	path := filepath.Join(p.root, filepath.FromSlash(name))
	file := p.handler.session.Snapshot().file(path)
	if file == nil {
		p.Fatalf("no file %s", name)
	}
	at := strings.Index(string(file.Content()), before+after)
	if at < 0 {
		p.Fatalf("%s has no %q", name, before+after)
	}
	tree, err := file.Tree(context.Background())
	if err != nil {
		p.Fatal(err)
	}
	return tree.PositionAt(at + len(before))
}

func (p *passedTester) hover(name, marked string) string {
	p.Helper()
	pos := p.find(name, marked)
	if hover := requestHover(p.T, p.handler, p.uri(name), pos.Line, pos.Character); hover != nil {
		return hover.Contents.Value
	}
	return ""
}

func (p *passedTester) edit(name, text string) {
	p.Helper()
	params := map[string]any{"textDocument": map[string]any{"uri": p.uri(name), "version": 2}, "contentChanges": []any{map[string]any{"text": text}}}
	if _, err := p.handler.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(p.T, params)); err != nil {
		p.Fatal(err)
	}
}

func (p *passedTester) close(name string) {
	p.Helper()
	params := mustJSON(p.T, map[string]any{"textDocument": map[string]any{"uri": p.uri(name)}})
	if _, err := p.handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, params); err != nil {
		p.Fatal(err)
	}
	p.wait()
}

func (p *passedTester) write(name, text string, kind int) {
	p.Helper()
	writeFile(p.T, filepath.Join(p.root, filepath.FromSlash(name)), text)
	p.changed(name, kind)
}

// caller is a module that loads host.nix with the text of call.
func caller(call string) string {
	return `{ config, lib, pkgs, ... }:
let
  cfg = config.my.web;
  other = config.networking.firewall;
  fragment = file: import file { inherit config lib cfg; };
in
{
  config = lib.mkMerge [ (` + call + `) ];
}
`
}

const host = `{ lib, cfg, ... }: { a = cfg.mode; }`

func TestPassedOption(t *testing.T) {
	for _, tc := range []struct {
		name, call string
		more       map[string]string // more files, or others in place of host.nix
		known      bool
	}{
		{name: "import", call: "import ./host.nix { inherit lib cfg; }", known: true},
		{name: "a value", call: "import ./host.nix { inherit lib; cfg = config.my.web; }", known: true},
		{name: "inherit from", call: "import ./host.nix (let s = { cfg = config.my.web; }; in { inherit lib; inherit (s) cfg; })", known: true},
		{name: "a local set", call: "let args = { inherit lib cfg; }; in import ./host.nix args", known: true},
		{name: "a merge", call: "import ./host.nix ({ cfg = other; } // { inherit lib cfg; })", known: true},
		{name: "the left of a merge", call: "import ./host.nix ({ inherit cfg; } // { inherit lib; })", known: true},
		{name: "a merge with an unknown set", call: "import ./host.nix ({ inherit cfg; } // pkgs.x)"},
		{name: "a merge with a computed name", call: `import ./host.nix ({ inherit cfg; } // { ${"c" + "fg"} = 1; })`},
		{name: "wrapper", call: "fragment ./host.nix", known: true},
		{name: "wrapper in parens", call: "(fragment (./host.nix))", known: true},
		{name: "inline wrapper", call: "(f: import f { inherit lib cfg; }) ./host.nix", known: true},
		{name: "map of a wrapper", call: "lib.mkMerge (map fragment [ ./host.nix ./other.nix ])", known: true},
		{name: "map of a function", call: "lib.mkMerge (builtins.map (f: import f { inherit lib cfg; }) [ ./host.nix ])", known: true},
		{name: "callPackage", call: "pkgs.callPackage ./host.nix { inherit cfg; }", known: true},
		{name: "callPackage without the name", call: "pkgs.callPackage ./host.nix { }"},
		{name: "an override of a package", call: "(pkgs.callPackage ./host.nix { inherit cfg; }).override { cfg = other; }"},
		{name: "twice the same", call: "[ (import ./host.nix { inherit lib cfg; }) (fragment ./host.nix) ]", known: true},
		{name: "twice another", call: "[ (import ./host.nix { inherit lib cfg; }) (import ./host.nix { inherit lib; cfg = other; }) ]"},
		{name: "another file differs", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ config, lib, ... }: import ./host.nix { inherit lib; cfg = config.other; }"}},
		{name: "another file agrees", call: "fragment ./host.nix", known: true, more: map[string]string{
			"sub/b.nix": "{ config, lib, ... }: import ../host.nix { inherit lib; cfg = config.my.web; }"}},
		{name: "another file cannot be read", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ load, ... }: load ./host.nix"}},
		{name: "a path in a name", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ load, ... }: let file = ./host.nix; in load file"}},
		{name: "a caller with another set", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "args: import ./host.nix args"}},
		{name: "a caller that is not known", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ cfg, lib }: import ./host.nix { inherit cfg lib; }"}},
		{name: "a caller with an error", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ x, lib }: { a = ; b = import ./host.nix x (; }"}},
		{name: "a module too", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ imports = [ ./host.nix ]; }"}},
		{name: "a module of a system", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "{ lib }: lib.nixosSystem { modules = [ ./host.nix ]; }"}},
		{name: "through a folder", call: "import ./web { inherit lib cfg; }", known: true, more: map[string]string{
			"web/default.nix": "{ lib, cfg }: import ../host.nix { inherit lib cfg; }",
			"b.nix":           "{ lib }: { src = ./web; files = lib.fileset.toSource { root = ./web; }; clean = lib.cleanSource ./web; }"}},
		{name: "through a folder that is an optional module", call: "import ./web { inherit lib cfg; }", more: map[string]string{
			"web/default.nix": "{ lib, cfg }: import ../host.nix { inherit lib cfg; }",
			"b.nix":           "{ lib }: { imports = lib.optional true ./web; }"}},
		{name: "a computed path", call: "fragment ./host.nix", more: map[string]string{
			"sub/b.nix": "{ root }: import (root + \"/host.nix\") { cfg = 1; }"}},
		{name: "an interpolated path", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "map (n: import ./${n}.nix { }) [ \"host\" ]"}},
		{name: "an interpolated string", call: "fragment ./host.nix", more: map[string]string{
			"sub/b.nix": "{ root }: import \"${root}/host.nix\" { cfg = 1; }"}},
		{name: "a folder that is read", call: "fragment ./host.nix", more: map[string]string{
			"b.nix": "map (n: import (./. + \"/${n}\") { }) (builtins.attrNames (builtins.readDir ./.))"}},
		{name: "a comment", call: "fragment ./host.nix", known: true, more: map[string]string{
			"b.nix": "# load ./host.nix\n{ }"}},
		{name: "another host.nix", call: "fragment ./host.nix", known: true, more: map[string]string{
			"sub/b.nix": "{ load }: load ./host.nix", "sub/host.nix": "{ }"}},
		{name: "no caller", call: "{ }"},
		{name: "a default", call: "import ./host.nix { inherit lib; }", more: map[string]string{
			"host.nix": "{ lib, cfg ? { }, ... }: { a = cfg.mode; }"}},
		{name: "a default that nobody uses", call: "import ./host.nix { inherit lib cfg; }", known: true, more: map[string]string{
			"host.nix": "{ lib, cfg ? { }, ... }: { a = cfg.mode; }"}},
		{name: "shadowed by let", call: "fragment ./host.nix", more: map[string]string{
			"host.nix": "{ lib, cfg, ... }: let cfg = lib.x; in { a = cfg.mode; }"}},
		{name: "shadowed by a function", call: "fragment ./host.nix", more: map[string]string{
			"host.nix": "{ lib, cfg, ... }: { b = cfg: { a = cfg.mode; }; }"}},
		{name: "a simple parameter", call: "import ./host.nix cfg", known: true, more: map[string]string{
			"host.nix": "cfg: { a = cfg.mode; }"}},
		{name: "curried", call: "import ./host.nix { inherit lib; } { inherit cfg; }", known: true, more: map[string]string{
			"host.nix": "{ lib }: { cfg }: { a = cfg.mode; }"}},
		{name: "curried and half applied", call: "import ./host.nix { inherit lib; }", more: map[string]string{
			"host.nix": "{ lib }: { cfg }: { a = cfg.mode; }"}},
		{name: "the name of all arguments", call: "fragment ./host.nix", known: true, more: map[string]string{
			"host.nix": "{ lib, ... }@args: let cfg = args.cfg; in { a = cfg.mode; }"}},
		{name: "a set in the arguments", call: "import ./host.nix { ctx = { inherit cfg; }; }", known: true, more: map[string]string{
			"host.nix": "{ ctx }: let inherit (ctx) cfg; in { a = cfg.mode; }"}},
		{name: "a name for it", call: "fragment ./host.nix", known: true, more: map[string]string{
			"host.nix": "{ lib, cfg, ... }: let c = cfg; in { a = c.mode; }"}},
		{name: "a part above", call: "import ./host.nix { inherit lib; my = config.my; }", known: true, more: map[string]string{
			"host.nix": "{ lib, my, ... }: { a = my.web.mode; }"}},
		{name: "through another file", call: "fragment ./middle.nix", known: true, more: map[string]string{
			"middle.nix": "{ lib, cfg, ... }: import ./host.nix { inherit lib cfg; }"}},
		{name: "through all arguments", call: "fragment ./middle.nix", known: true, more: map[string]string{
			"middle.nix": "{ lib, ... }@args: import ./host.nix args"}},
		{name: "a cycle", call: "{ }", more: map[string]string{
			"b.nix": "{ lib, cfg }: import ./c.nix { inherit lib cfg; }",
			"c.nix": "{ lib, cfg }: [ (import ./b.nix { inherit lib cfg; }) (import ./host.nix { inherit lib cfg; }) ]"}},
		{name: "a file that loads itself", call: "{ }", more: map[string]string{
			"host.nix": "{ lib, cfg, ... }: [ (import ./host.nix { inherit lib cfg; }) { a = cfg.mode; } ]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"options.nix": ownModule, "default.nix": caller(tc.call), "host.nix": host}
			maps.Copy(files, tc.more)
			p := newPassedTester(t, files)
			at := ".mo" + cursorMark + "de"
			got := p.hover("host.nix", at)
			if known := strings.Contains(got, "How to serve."); known != tc.known {
				t.Errorf("hover: %q, want the option: %v", got, tc.known)
			}
			pos := p.find("host.nix", at)
			to := requestDefinition(t, p.handler, p.uri("host.nix"), pos.Line, pos.Character)
			if known := to != nil && strings.HasSuffix(to.URI, "/options.nix"); known != tc.known {
				t.Errorf("definition: %v, want the option: %v", to, tc.known)
			}
		})
	}
}

// A chain that is longer than the limit has no answer.
func TestPassedThroughManyFiles(t *testing.T) {
	for _, tc := range []struct {
		files int
		known bool
	}{{maxImportHops - 1, true}, {maxImportHops + 1, false}} {
		files := map[string]string{"options.nix": ownModule, "default.nix": caller("fragment ./f1.nix")}
		for i := 1; i < tc.files; i++ {
			files[fmt.Sprintf("f%d.nix", i)] = fmt.Sprintf("{ lib, cfg, ... }: import ./f%d.nix { inherit lib cfg; }", i+1)
		}
		last := fmt.Sprintf("f%d.nix", tc.files)
		files[last] = host
		p := newPassedTester(t, files)
		if got := p.hover(last, "cfg.mo▮de"); strings.Contains(got, "How to serve.") != tc.known {
			t.Errorf("%d files: got %q", tc.files, got)
		}
	}
}

func TestPassedOptionCompletion(t *testing.T) {
	p := newPassedTester(t, map[string]string{"options.nix": ownModule, "default.nix": caller("fragment ./host.nix"), "host.nix": host, "alone.nix": host})
	for _, tc := range []struct {
		file, src string
		want      []string
	}{
		{"host.nix", "{ lib, cfg, ... }: { a = cfg.▮; }", []string{"enable", "mode", "sites"}},
		{"host.nix", "{ lib, cfg, ... }: { a = cfg.▮", []string{"enable", "mode", "sites"}},
		{"host.nix", "{ lib, cfg, ... }: { a = lib.mkIf cfg.mo▮ }", []string{"mode"}},
		{"host.nix", "{ lib, cfg, ... }: { inherit (cfg) ▮ }", []string{"enable", "mode", "sites"}},
		{"host.nix", "{ lib, cfg, ... }: { a = cfg: cfg.▮; }", nil},
		{"alone.nix", "{ lib, cfg, ... }: { a = cfg.▮; }", nil},
	} {
		at := strings.Index(tc.src, cursorMark)
		src := strings.Replace(tc.src, cursorMark, "", 1)
		openDocument(t, p.handler, p.uri(tc.file), src)
		got := listLabels(requestCompletionList(t, p.handler, p.uri(tc.file), 0, at))
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.src, got, tc.want)
		}
	}
}

func TestPassedOptionReferences(t *testing.T) {
	files := map[string]string{
		"options.nix": ownModule,
		"default.nix": caller("[ (fragment ./host.nix) (fragment ./inherits.nix) (import ./middle.nix { my = config.my; }) ]"),
		// None of these has the words my and web.
		"host.nix":     host,
		"inherits.nix": "{ lib, cfg, ... }: { inherit (cfg) mode; }",
		"middle.nix":   "{ my }: import ./deep.nix { inherit my; }",
		"deep.nix":     "{ my }: let c = my.web; in { a = c.mode; }",
		"plain.nix":    "{ config, ... }: { a = config.my.web.mode; }",
		"alone.nix":    host,
		"other.nix":    "{ lib, cfg, ... }: { a = cfg.mode; }",
		"calls.nix":    "{ config, lib, ... }: import ./other.nix { inherit lib; cfg = config.other.web; }",
		"shadow.nix":   "{ x }: { a = x.mode; }",
	}
	p := newPassedTester(t, files)
	want := []string{"deep.nix", "host.nix", "inherits.nix", "options.nix", "plain.nix"}
	for _, from := range [][2]string{{"options.nix", "mo▮de = lib"}, {"host.nix", "cfg.mo▮de"}, {"deep.nix", "c.mo▮de"}, {"plain.nix", "web.mo▮de"}, {"inherits.nix", "mo▮de"}} {
		pos := p.find(from[0], from[1])
		var got []string
		for _, l := range requestReferences(t, p.handler, p.uri(from[0]), pos.Line, pos.Character, true) {
			got = append(got, l.URI[strings.LastIndex(l.URI, "/")+1:])
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("from %s: got %v, want %v", from[0], got, want)
		}
		checkUses(t, p.handler, p.uri(from[0]), pos)
	}
}

// The answer follows every caller, whether it is saved or not.
func TestPassedFollowsCallers(t *testing.T) {
	p := newPassedTester(t, map[string]string{"options.nix": ownModule, "default.nix": caller("fragment ./host.nix"), "host.nix": host})
	want := func(step string, known bool) {
		t.Helper()
		for range 2 { // the second answer is a kept one
			if got := p.hover("host.nix", "cfg.mo▮de"); strings.Contains(got, "How to serve.") != known {
				t.Errorf("%s: got %q, want the option: %v", step, got, known)
			}
		}
	}
	want("at first", true)

	openDocument(t, p.handler, p.uri("default.nix"), caller("fragment ./host.nix"))
	want("caller open", true)
	p.edit("default.nix", caller("import ./host.nix { cfg = other; }"))
	want("caller edited", false)
	p.edit("default.nix", caller("import ./host.nix { cfg = config.my.web; }"))
	want("caller edited again", true)
	p.edit("default.nix", caller("{ }"))
	want("call gone from the buffer", false)
	p.close("default.nix")
	want("buffer dropped", true)

	openDocument(t, p.handler, p.uri("new.nix"), "{ load }: { }")
	want("another buffer", true)
	p.edit("new.nix", "{ load }: load ./host.nix")
	want("another buffer has a caller", false)
	p.close("new.nix")
	want("the new file is not saved", true)

	p.write("late.nix", "{ config, ... }: import ./host.nix { cfg = config.other; }", 1)
	want("caller added", false)
	p.write("late.nix", "{ config, ... }: import ./host.nix { cfg = config.my.web; }", 2)
	want("caller written", true)
	p.write("late.nix", "{ imports = [ ./host.nix ]; }", 2)
	want("a module too", false)
	if err := os.Remove(filepath.Join(p.root, "late.nix")); err != nil {
		t.Fatal(err)
	}
	p.changed("late.nix", 3)
	want("caller deleted", true)

	openDocument(t, p.handler, p.uri("host.nix"), host)
	p.edit("host.nix", "{ lib, cfg, ... }: { b = 1; a = cfg.mode; }")
	want("the file itself edited", true)

	p.write("default.nix", caller("fragment ./middle.nix"), 2)
	p.write("middle.nix", "{ lib, cfg, ... }: import ./host.nix { inherit lib cfg; }", 1)
	want("through a new file", true)
	p.write("default.nix", caller("import ./middle.nix { cfg = other; }"), 2)
	want("a caller of the caller", false)
}

// What a closed file says about others holds until the editor reports a change of it, so
// that typing in a caller does not read all the other files again.
func TestPassedKeepsClosedFiles(t *testing.T) {
	p := newPassedTester(t, map[string]string{
		"default.nix": caller("import ./host.nix { inherit lib cfg; }"),
		"other.nix":   `let f = n: import ./${n}; in f "x.nix"`,
		"options.nix": ownModule,
		"host.nix":    host,
	})
	known := func(when string, want bool) {
		t.Helper()
		if got := p.hover("host.nix", "cfg.mo▮de"); strings.Contains(got, "How to serve.") != want {
			t.Errorf("%s: hover = %q, want known = %v", when, got, want)
		}
	}
	openDocument(t, p.handler, p.uri("default.nix"), caller("import ./host.nix { inherit lib cfg; }"))
	known("at first", true)
	writeFile(t, filepath.Join(p.root, "other.nix"), "{ load }: load ./host.nix")
	p.edit("default.nix", caller("import ./host.nix { inherit cfg lib; }"))
	known("edited a caller", true)
	p.changed("other.nix", 2)
	known("the other file is reported", false)
}

// A path that ends in a value is no call of the file if the code says all the names.
func TestPassedWithKnownNames(t *testing.T) {
	for _, tc := range []struct {
		name, other string
		known       bool
	}{
		{"other names", `{ root }: let f = n: import (root + "/mods/${n}"); in [ (f "x.nix") (f "y.nix") ]`, true},
		{"other names in a set", `{ root }: let s = { a = f "x.nix"; }; f = n: import (root + "/mods/${n}") { }; in s`, true},
		{"other names of a literal", `let f = n: import ./mods/${n}; in f "x.nix"`, true},
		{"other names without the ending", `let f = n: import ./mods/${n}.nix; in f "x"`, true},
		{"a list of other names", `{ root }: map (n: import (root + "/mods/${n}")) [ "x.nix" "y.nix" ]`, true},
		{"a named function and a list", `{ root }: let f = n: import (root + "/mods/${n}"); in map f [ "x.nix" ]`, true},
		{"for a file set", `{ lib, root, names }: lib.fileset.unions (map (n: root + "/mods/${n}") names)`, true},
		{"this name", `{ root }: let f = n: import (root + "/mods/${n}"); in [ (f "x.nix") (f "host.nix") ]`, false},
		{"this name without the ending", `let f = n: import ./mods/${n}.nix; in f "host"`, false},
		{"this name with a folder", `let f = n: import ./${n}; in f "mods/host.nix"`, false},
		{"this name in a list", `{ root }: map (n: import (root + "/mods/${n}")) [ "x.nix" "host.nix" ]`, false},
		{"a name from outside", `{ root, m }: let f = n: import (root + "/mods/${n}"); in [ (f "x.nix") (f m) ]`, false},
		{"a list from outside", `{ root, names }: map (n: import (root + "/mods/${n}")) names`, false},
		{"a list with a value", `{ root, m }: map (n: import (root + "/mods/${n}")) [ "x.nix" m ]`, false},
		{"a function that goes on", `{ root, g }: let f = n: import (root + "/mods/${n}"); in [ (f "x.nix") (g f) ]`, false},
		{"a function in a set", `{ root }: rec { f = n: import (root + "/mods/${n}"); x = f "x.nix"; }`, false},
		{"another value", `{ root, m }: let f = n: import (root + "/mods/${m}"); in f "x.nix"`, false},
		{"a name twice", `{ root }: let f = n: import (root + "/mods/${n}${n}"); in f "x.nix"`, true},
		{"two values", `{ root, m }: let f = n: import (root + "/mods/${n}${m}"); in f "x.nix"`, false},
		{"for a filtered file set", `{ lib, root, n }: { x = lib.fileset.fileFilter (f: f.hasExt "ts") (root + "/${n}"); y."mods/host.nix" = 1; }`, true},
		{"after another function", `{ load, root, n }: { x = load { } (root + "/${n}"); y."mods/host.nix" = 1; }`, false},
		{"names with a dot", `{ a, b }: { x = [ "${a}.${b}" ]; y."mods/host.nix" = 1; }`, true},
		{"a folder with other endings", `{ lib, root }: let all = builtins.readDir ./mods; names = lib.filter (n: all.${n} == "regular" && lib.hasSuffix "-checks.nix" n) (lib.attrNames all); in map (n: import (./mods + "/${n}")) names`, true},
		{"a folder filtered in place", `{ lib, names }: map (n: import (./mods + "/${n}")) (builtins.filter (lib.hasSuffix "-checks.nix") names)`, true},
		{"a folder with this ending", `{ lib, names }: map (n: import (./mods + "/${n}")) (lib.filter (n: lib.hasSuffix "st.nix" n) names)`, false},
		{"a filter with or", `{ lib, names }: map (n: import (./mods + "/${n}")) (lib.filter (n: lib.hasSuffix "-checks.nix" n || n != "x") names)`, false},
		{"a filter that says no", `{ lib, names }: map (n: import (./mods + "/${n}")) (lib.filter (n: n != "x" && !(lib.hasSuffix "-checks.nix" n)) names)`, false},
		{"a filter of something else", `{ lib, names, m }: map (n: import (./mods + "/${n}")) (lib.filter (n: lib.hasSuffix "-checks.nix" m) names)`, false},
		{"another function", `{ lib, names }: map (n: import (./mods + "/${n}")) (lib.sort (n: lib.hasSuffix "-checks.nix" n) names)`, false},
		{"a computed name", `{ root, m }: let f = n: import (root + "/mods/${n}"); in f "${m}.nix"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPassedTester(t, map[string]string{
				"web.nix":       caller("import ./mods/host.nix { inherit lib cfg; }"),
				"options.nix":   ownModule,
				"mods/host.nix": host,
				"other.nix":     tc.other,
			})
			if got := p.hover("mods/host.nix", "cfg.mo▮de"); strings.Contains(got, "How to serve.") != tc.known {
				t.Errorf("hover = %q, want known = %v", got, tc.known)
			}
		})
	}
}

// The folder that a string names can also be in the way to the workspace.
func TestBuiltPathMentions(t *testing.T) {
	for _, tc := range []struct {
		src, target string
		want        bool
	}{
		{`{ root, n }: import (root + "/nix/${n}.nix")`, "/nix/builds/p/nix/a.nix", true},
		{`{ root, n }: import "${root}/nix/${n}"`, "/home/nix/p/nix/a.nix", true},
		{`{ root, n }: import (root + "/nix/${n}.nix")`, "/nix/nix/a.nix", true},
		{`{ root, n }: import (root + "/nix/${n}.nix")`, "/nix/builds/p/lib/a.nix", false},
		{`{ root, n }: import (root + "/${n}/a.nix")`, "/nix/builds/p/lib/a.nix", true},
	} {
		mentions := mentionsOf("/nix/builds/p/b.nix", []byte(tc.src))
		if _, _, at := mentions.of(tc.target); (len(at) > 0) != tc.want {
			t.Errorf("%s: leads to %s = %v, want %v", tc.src, tc.target, !tc.want, tc.want)
		}
	}
}
