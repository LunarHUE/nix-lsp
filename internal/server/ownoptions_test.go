package server

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const ownModule = `{ config, lib, ... }:
let cfg = config.my.web; in {
  options.my.web = {
    enable = lib.mkEnableOption "the web server";
    mode = lib.mkOption {
      type = lib.types.enum [ "fast" "safe" ];
      default = "safe";
      description = "How to serve.";
    };
    sites = lib.mkOption {
      type = lib.types.attrsOf (lib.types.submodule { options.root = lib.mkOption { type = lib.types.path; }; });
      default = { };
    };
  };
  config = lib.mkIf cfg.enable { networking.firewall.enable = true; };
}
`

// ownTester is a workspace with options of its own and the fixture list.
type ownTester struct {
	*testing.T
	*slotTester
}

func newOwnTester(t *testing.T, files map[string]string) *ownTester {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	o := &ownTester{t, &slotTester{handler: newTestHandler(), root: root}}
	t.Cleanup(o.handler.Close)
	initWithDatasets(t, o.handler, root, optionsFixturePath(t), packagesFixturePath(t))
	o.wait()
	return o
}

func (o *ownTester) wait() {
	o.Helper()
	settle(o.T, o.handler)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := o.handler.waitOwnOptions(ctx); err != nil {
		o.Fatal(err)
	}
}

func (o *ownTester) uri(name string) string { return mustURI(o.T, filepath.Join(o.root, name)) }

// hoverAt returns the text of a hover at the cursor mark in src.
func (o *ownTester) hoverAt(src string) string {
	o.Helper()
	i := strings.Index(src, cursorMark)
	src = strings.Replace(src, cursorMark, "", 1)
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		o.Fatal(err)
	}
	openDocument(o.T, o.handler, o.uri("asks.nix"), src)
	pos := tree.PositionAt(i)
	if hover := requestHover(o.T, o.handler, o.uri("asks.nix"), pos.Line, pos.Character); hover != nil {
		return hover.Contents.Value
	}
	return ""
}

// notify reports a change of a file on disk.
func (o *ownTester) changed(name string, kind int) {
	o.Helper()
	params := mustJSON(o.T, map[string]any{"changes": []any{map[string]any{"uri": o.uri(name), "type": kind}}})
	if _, err := o.handler.Handle(context.Background(), lsp.MethodWorkspaceDidChangeWatchedFiles, params); err != nil {
		o.Fatal(err)
	}
	o.wait()
}

func TestOwnOptionHover(t *testing.T) {
	o := newOwnTester(t, map[string]string{"modules/web.nix": ownModule})
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"{ config, ... }: { my.web.ena▮ble = true; }", []string{"my.web.enable", "Whether to enable the web server.", "boolean", "false", "modules/web.nix"}},
		{"{ config, ... }: { a = config.my.web.mo▮de; }", []string{"How to serve.", `one of "fast", "safe"`, `"safe"`}},
		{"{ config, ... }: let cfg = config.my.web; in { a = cfg.mo▮de; }", []string{"How to serve."}},
		{"{ config, lib, ... }: { config = lib.mkIf config.x { my.web = lib.mkMerge [ { mo▮de = \"fast\"; } ]; }; }", []string{"How to serve."}},
		{"{ config, ... }: { my.web.sites.blog.ro▮ot = ./.; }", []string{"my.web.sites.blog.root", "absolute path"}},
		{"{ config, lib, ... }: { config = lib.mkIf config.x { networking.firewall.ena▮ble = true; }; }", []string{"networking.firewall.enable"}},
		{"{ config, ... }: { my.web.no▮pe = 1; }", nil},
	} {
		got := o.hoverAt(tc.src)
		if len(tc.want) == 0 && got != "" {
			t.Errorf("%s\ngot %s, want no hover", tc.src, got)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s\ngot %s\nwithout %q", tc.src, got, want)
			}
		}
	}
}

func TestOwnOptionCompletion(t *testing.T) {
	o := newOwnTester(t, map[string]string{"web.nix": ownModule, "group.nix": `{ lib, ... }: { options.networking.firewall.mine = lib.mkOption { }; }`})
	for _, tc := range []slotCase{
		{"names", "{ config, ... }: { my.web = { ▮ }; }", []string{"enable", "mode", "sites"}},
		{"below a name", "{ config, ... }: { my.▮ }", []string{"web"}},
		{"inside of a wrapper", "{ config, lib, ... }: { my.web = lib.mkOptionDefault { ▮ }; }", []string{"enable", "mode", "sites"}},
		{"inside of a submodule", "{ config, ... }: { my.web.sites.blog = { ▮ }; }", []string{"root"}},
		{"enum value", "{ config, ... }: { my.web.mode = \"▮\"; }", []string{"fast", "safe"}},
		{"in a group of nixpkgs", "{ config, ... }: { networking.firewall = { ▮ }; }", []string{"allowedTCPPorts", "enable", "mine"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, _ := o.complete(t, tc.src)
			got := listLabels(list)
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	if got := optionType(o.handler.optionViews(filepath.Join(o.root, "a.nix")), []string{"my", "web", "enable"}); got != "boolean" {
		t.Errorf("the type is %q", got)
	}
}

func TestOwnOptionsFollowChanges(t *testing.T) {
	o := newOwnTester(t, map[string]string{
		"web.nix":        ownModule,
		"lib.nix":        `{ lib }: { mkThing = name: about: { options.my.${name}.level = lib.mkOption { description = about; }; }; }`,
		"thing.nix":      `{ myLib, ... }: myLib.mkThing "thing" "one"`,
		"other.nix":      `{ myLib, ... }: myLib.mkOther "late"`,
		"sub/module.nix": `{ lib, ... }: { options.name = lib.mkOption { }; options.deep.er = lib.mkOption { }; }`,
	})
	has := func(path, want string) {
		t.Helper()
		o.wait()
		text, n := optionMarkdown(o.handler.optionViews(""), strings.Split(path, "."))
		if found := n == len(strings.Split(path, ".")); found != (want != "") || !strings.Contains(text, want) {
			t.Errorf("%s: got %q, want %q", path, text, want)
		}
	}
	change := func(name, text string) {
		t.Helper()
		params := map[string]any{"textDocument": map[string]any{"uri": o.uri(name), "version": 2}, "contentChanges": []any{map[string]any{"text": text}}}
		if _, err := o.handler.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(t, params)); err != nil {
			t.Fatal(err)
		}
	}
	tell := func(method, name string) {
		t.Helper()
		if _, err := o.handler.Handle(context.Background(), method, mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": o.uri(name)}})); err != nil {
			t.Fatal(err)
		}
	}
	has("my.thing.level", "one")

	// An edit counts before it is saved, and is forgotten when the editor drops it.
	openDocument(t, o.handler, o.uri("web.nix"), ownModule)
	change("web.nix", strings.Replace(ownModule, "mode = ", "speed = ", 1))
	has("my.web.speed", "How to serve.")
	has("my.web.mode", "")
	tell(lsp.MethodTextDocumentDidClose, "web.nix")
	has("my.web.speed", "")
	has("my.web.mode", "How to serve.")

	// A saved helper changes the options that others declare with it.
	writeFile(t, filepath.Join(o.root, "lib.nix"), `{ lib }: { mkThing = name: about: { options.my.${name}.size = lib.mkOption { description = about; }; }; }`)
	tell(lsp.MethodTextDocumentDidSave, "lib.nix")
	has("my.thing.size", "one")
	has("my.thing.level", "")

	// A new helper is found in files that had no option before.
	writeFile(t, filepath.Join(o.root, "lib2.nix"), `{ lib }: { mkOther = name: { options.my.${name}.on = lib.mkEnableOption name; }; }`)
	o.changed("lib2.nix", 1)
	has("my.late.on", "Whether to enable late.")

	// A file that becomes a submodule has no options at the top.
	has("deep.er", "deep.er")
	writeFile(t, filepath.Join(o.root, "uses.nix"), `{ lib, ... }: { options.my.sub = lib.mkOption { type = lib.types.submodule ./sub/module.nix; }; }`)
	o.changed("uses.nix", 1)
	has("my.sub.deep.er", "deep.er")
	has("deep.er", "")

	if err := os.Remove(filepath.Join(o.root, "web.nix")); err != nil {
		t.Fatal(err)
	}
	o.changed("web.nix", 3)
	has("my.web.mode", "")
	has("my.late.on", "late")
}

// The evaluated list knows best, then comes the downloaded one, then the source.
func TestOwnOptionPrecedence(t *testing.T) {
	o := newOwnTester(t, map[string]string{"a.nix": `{ lib, ... }: {
  options.networking.firewall.enable = lib.mkOption { description = "From the source."; };
  options.mine.enable = lib.mkOption { description = "From the source."; };
  options.mine.only = lib.mkOption { description = "From the source."; };
}`})
	of := func(path ...string) string {
		text, _ := optionMarkdown(o.handler.optionViews(""), path)
		return text
	}
	if got := of("networking", "firewall", "enable"); got == "" || strings.Contains(got, "From the source.") {
		t.Errorf("nixpkgs lost its description: %q", got)
	}
	if got := of("mine", "enable"); !strings.Contains(got, "From the source.") {
		t.Errorf("own option: %q", got)
	}
	o.handler.Close()

	c := newEvalClient(t, map[string]string{"mine.nix": `{ lib, ... }: { options.mine = { enable = lib.mkOption { description = "From the source."; }; only = lib.mkOption { description = "Only there."; }; }; }`, "host.nix": "{\n  mine.enable = true;\n  mine.only = 1;\n}\n"})
	c.answer("children.json", `["mine","home-manager"]`)
	c.answer("list.json", optionEntries)
	c.start(evalOn)
	c.hoverWith("host.nix", 1, 9, "My own option.")
	c.hoverWith("host.nix", 2, 9, "Only there.")
}

// nixpkgs' modules are in the downloaded list.
func TestOwnOptionsSkipNixpkgs(t *testing.T) {
	o := newOwnTester(t, map[string]string{
		"nixpkgs/nixos/modules/module-list.nix": "[ ./a.nix ]",
		"nixpkgs/nixos/modules/a.nix":           ownModule,
		"b.nix":                                 `{ lib, ... }: { options.b.c = lib.mkOption { }; }`,
	})
	if n := o.handler.own.index.Load().Len(); n != 1 {
		t.Errorf("%d options, want 1", n)
	}
	openDocument(t, o.handler, o.uri(filepath.Join("nixpkgs", "nixos", "modules", "a.nix")), ownModule)
	o.wait()
	if n := o.handler.own.index.Load().Len(); n != 5 {
		t.Errorf("%d options with the open file, want 5", n)
	}
}

// A helper can return a submodule that has its options in a file of its own.
func TestOwnOptionsSubmoduleHelper(t *testing.T) {
	o := newOwnTester(t, map[string]string{
		"lib/types.nix": `{ lib }: { thingType = args: lib.types.submoduleWith { modules = [ ./thing.nix ]; }; }`,
		"lib/thing.nix": `{ lib, ... }: { options.size = lib.mkOption { description = "How big."; }; }`,
		"module.nix":    `{ lib, myLib, ... }: let thing = myLib.thingType { }; in { options.my.things = lib.mkOption { type = lib.types.attrsOf thing; }; }`,
	})
	if got := o.hoverAt("{ my.things.a.si▮ze = 1; }"); !strings.Contains(got, "How big.") {
		t.Errorf("got %q", got)
	}
}

// The index takes small changes on top of the last full one. Many of them build it anew.
func TestOwnOptionsUpdate(t *testing.T) {
	file := func(names ...string) *declaringFile {
		f := &declaringFile{}
		for _, name := range names {
			f.result.Options = append(f.result.Options, options.Doc{Loc: []string{"my", name}, Type: "boolean"})
		}
		return f
	}
	own := &ownOptions{files: map[string]*declaringFile{"a.nix": file("a", "both"), "b.nix": file("b", "both")}}
	own.update(nil, true)
	built := own.built
	step := func(name string, now *declaringFile) {
		t.Helper()
		pass := &ownPass{}
		pass.compare(own.files[name].result, now.result)
		own.files[name] = now
		own.update(pass.changed, false)
		if got, want := own.index.Load().Len(), len(joinOptions(own.files, nil)); got != want {
			t.Errorf("%d options, want %d", got, want)
		}
	}
	step("a.nix", file("new"))
	step("b.nix", file("b", "newer"))
	for _, name := range []string{"b", "new", "newer"} {
		if _, ok := own.index.Load().Lookup([]string{"my", name}); !ok {
			t.Errorf("my.%s is lost", name)
		}
	}
	if own.built != built {
		t.Error("a small change built the whole index")
	}
	var many []string
	for i := range ownChanges {
		many = append(many, "n"+strconv.Itoa(i))
	}
	step("a.nix", file(many...))
	if own.built == built || len(own.since) != 0 {
		t.Error("many changes did not build the index")
	}
	step("a.nix", file())
	step("b.nix", file())
	if own.index.Load() != nil {
		t.Error("an index without options")
	}
}

func TestJoinDocs(t *testing.T) {
	a := options.Doc{Loc: []string{"a", "b"}, Type: "boolean", Description: "For Linux.", Default: "true", Declarations: []string{"l.nix"}}
	b := options.Doc{Loc: a.Loc, Type: "string", Description: "For macOS.", Default: "false", Declarations: []string{"m.nix"}}
	got := joinDocs(a, b)
	if got.Type != "boolean, or in another file string" || got.Default != "" || !got.DefaultUnknown ||
		got.Description != "For Linux.\n\nFor macOS." || len(got.Declarations) != 2 {
		t.Errorf("got %+v", got)
	}
	if same := joinDocs(a, a); same.Type != a.Type || same.Default != a.Default || same.Description != a.Description {
		t.Errorf("the same twice: %+v", same)
	}
}

// A name that two files define must not hide the other helpers of these files.
func TestOwnOptionsHelperDefinedTwice(t *testing.T) {
	helper := "mk%s = d: lib.mkOption { type = lib.types.str; description = d; };"
	one := func(name string) string { return strings.ReplaceAll(helper, "%s", name) }
	o := newOwnTester(t, map[string]string{
		"lib/a.nix": "{ lib }: { " + one("Both") + one("Mine") + " }",
		"lib/b.nix": "{ lib }: { " + one("Both") + one("Other") + " }",
		"web.nix":   `{ myLib, ... }: { options.my.web = { a = myLib.mkMine "from a"; b = myLib.mkOther "from b"; }; }`,
	})
	for name, want := range map[string]string{"a": "from a", "b": "from b"} {
		if got := o.hoverAt("{ config, ... }: { my.web.▮" + name + " = 1; }"); !strings.Contains(got, want) {
			t.Errorf("my.web.%s: got %q, want %q", name, got, want)
		}
	}
}

func TestOwnOptionsImportCreatedLater(t *testing.T) {
	o := newOwnTester(t, map[string]string{"web.nix": `{ lib, ... }: { options.my.web.mode = lib.mkOption { type = lib.types.enum (import ./modes.nix); }; }`})
	writeFile(t, filepath.Join(o.root, "modes.nix"), `[ "fast" "safe" ]`)
	o.changed("modes.nix", 1)
	if got := o.hoverAt("{ config, ... }: { my.web.▮mode = 1; }"); !strings.Contains(got, `one of "fast", "safe"`) {
		t.Errorf("got %q", got)
	}
}

// A file keeps its options while it is half typed.
func TestOwnOptionsHalfTyped(t *testing.T) {
	o := newOwnTester(t, map[string]string{"web.nix": ownModule})
	o.handler.own.eager = true
	openDocument(t, o.handler, o.uri("web.nix"), strings.Replace(ownModule, "enable = lib.mkEnableOption \"the web server\";", "x = [ { (", 1))
	o.wait()
	if got := o.hoverAt("{ config, ... }: { my.web.mo▮de = 1; }"); !strings.Contains(got, "How to serve.") {
		t.Errorf("got %q", got)
	}
	if n := o.handler.own.index.Load().Len(); n != 4 {
		t.Errorf("%d options, want 4", n)
	}
}

// Any set can have a name such as env, so one name has to be in a module.
func TestOwnOptionsWithOneName(t *testing.T) {
	o := newOwnTester(t, map[string]string{"env.nix": `{ lib, ... }: { options.name = lib.mkOption { }; options.env = lib.mkOption { type = lib.types.attrsOf lib.types.str; description = "Variables."; }; }`})
	for src, want := range map[string]string{
		"{ config, ... }: { e▮nv = { }; }":                                                            "Variables.",
		"{ config, ... }: { env.HO▮ME = 1; }":                                                         "Variables.",
		"{ config, lib, ... }: { config = lib.mkIf true { env.HO▮ME = 1; }; }":                        "Variables.",
		"{ config, ... }: { x = config.e▮nv; }":                                                       "Variables.",
		"{ config, ... }: let c = config; in { x = c.env.HO▮ME; }":                                    "Variables.",
		"{ networking.firewall.enable = true; networking.firewall.allowedTCPPorts = [ ]; en▮v = 1; }": "Variables.",
		"{ e▮nv = 1; name = 1; }":                                                                     "",
		"{ stdenv, ... }: stdenv.mkDerivation { env.HO▮ME = 1; }":                                     "",
		"{ config, ... }: { x = builtins.toJSON { e▮nv = 1; }; }":                                     "",
		"{ config, ... }: { x = [ { e▮nv = 1; } ]; }":                                                 "",
		"{ config, ... }: let x = { env.HO▮ME = 1; }; in { }":                                         "",
	} {
		if got := o.hoverAt(src); strings.Contains(got, "Variables.") != (want != "") {
			t.Errorf("%s\ngot %q, want %q", src, got, want)
		}
	}
}

const ownSubmodules = `{ config, lib, ... }:
let
  cfg = config.my.mail;
  inherit (lib) mkOption types;
  account = types.submodule ({ name, config, ... }: {
    options.imap.port = mkOption { type = types.port; description = "Port of IMAP."; };
    options.host = mkOption { type = types.str; description = "Host name."; };
    config = {
      imap.po▮rt = 1; #a
      ho▮st = name; #b
      x = config.imap.po▮rt; #c
      y = cfg.to▮p; #d
      z = builtins.toJSON { ho▮st = 1; }; #e
    };
  });
  plain = types.submodule ({ name, ... }: {
    options.size = mkOption { description = "How big."; };
    config.si▮ze = config.my.mail.to▮p; #f
  });
in {
  options.my.mail.top = mkOption { description = "At the top."; };
  options.my.mail.accounts = mkOption { type = types.attrsOf account; };
  options.my.mail.plain = mkOption { type = types.listOf plain; };
  config.my.mail.top = config.my.mail.accounts.a.imap.po▮rt; #g
}
`

// The paths in a submodule start at the option that has it.
func TestOwnOptionsInSubmodules(t *testing.T) {
	parts := strings.Split(ownSubmodules, cursorMark)
	o := newOwnTester(t, map[string]string{
		"asks.nix": strings.Join(parts, ""),
		"file.nix": `{ lib, ... }: { options.my.file = lib.mkOption { type = lib.types.submodule ./part.nix; }; }`,
		"part.nix": ownPart,
	})
	for i, want := range []string{"Port of IMAP.", "Host name.", "Port of IMAP.", "At the top.", "", "How big.", "At the top.", "Port of IMAP."} {
		src := strings.Join(parts[:i+1], "") + cursorMark + strings.Join(parts[i+1:], "")
		if got := o.hoverAt(src); !strings.Contains(got, want) || want == "" && strings.Contains(got, "Host name.") {
			t.Errorf("mark %d: got %q, want %q", i, got, want)
		}
	}
	openDocument(t, o.handler, o.uri("part.nix"), ownPart)
	if hover := requestHover(t, o.handler, o.uri("part.nix"), 2, 10); hover == nil || !strings.Contains(hover.Contents.Value, "Of the part.") {
		t.Errorf("a file that is a submodule: got %+v", hover)
	}
}

// Completion in a submodule offers the options of the submodule.
func TestOwnOptionCompletionInSubmodules(t *testing.T) {
	const head = `{ config, lib, ... }:
let
  cfg = config.my.mail;
  account = lib.types.submodule ({ name, config, ... }: {
    options.imap.port = lib.mkOption { type = lib.types.port; };
    options.imap.mode = lib.mkOption { type = lib.types.enum [ "plain" "tls" ]; };
    options.extra = lib.mkOption { type = lib.types.bool; };
    `
	const tail = `
  });
in {
  options.my.mail.top = lib.mkOption { };
  options.my.mail.accounts = lib.mkOption { type = lib.types.attrsOf account; };
}
`
	o := newOwnTester(t, map[string]string{
		"asks.nix": head + tail,
		"file.nix": `{ lib, ... }: { options.my.file = lib.mkOption { type = lib.types.submodule ./part.nix; }; }`,
		"part.nix": ownPart,
	})
	inside := func(src string) string { return head + src + tail }
	o.file = "asks.nix"
	o.run(t, []slotCase{
		{"names", inside("config = { imap = { ▮ }; };"), []string{"mode", "port"}},
		{"first name", inside("config = { ex▮ };"), []string{"extra"}},
		{"after a dot", inside("config.imap.▮"), []string{"mode", "port"}},
		{"read", inside("config.imap.port = config.imap.▮;"), []string{"mode", "port"}},
		{"read, half typed", inside("config.imap.port = config.imap.po▮"), []string{"port"}},
		{"value", inside(`config.imap.mode = "▮";`), []string{"plain", "tls"}},
		{"boolean", inside("config.extra = ▮;"), []string{"false", "true"}},
		{"config of the outer module", inside("config.imap.port = cfg.▮;"), []string{"accounts", "top"}},
		{"nobody's submodule", `{ lib, ... }: { x = lib.types.submodule ({ config, ... }: { config = { my.▮ }; }); }`, nil},
	})
	o.file = "part.nix"
	o.run(t, []slotCase{{"a file that is a submodule", strings.Replace(ownPart, "config.color = 1;", "config = { co▮ };", 1), []string{"color"}}})
}

const ownPart = `{ config, lib, ... }: {
  options.color = lib.mkOption { description = "Of the part."; };
  config.color = 1;
}
`

// A system configuration has the options of home-manager modules below a user, and those
// of its own modules only at the top.
func TestOwnOptionsOfHomeManager(t *testing.T) {
	option := func(path, about string) string {
		return "{ lib, ... }: { options." + path + ` = lib.mkOption { description = "` + about + `"; }; }`
	}
	o := newOwnTester(t, map[string]string{
		"modules/home-manager/shell.nix": option("my.shell.theme", "Of a user."),
		"modules/nixos/web.nix":          option("my.web.port", "Of the system."),
		"modules/nixos/shell.nix":        option("my.shell.all", "Of all users."),
		"modules/other.nix":              option("my.other.a", "Of nobody knows what."),
	})
	for src, want := range map[string]string{
		"{ config, ... }: { home-manager.users.me.my.shell.▮theme = 1; }":                 "Of a user.",
		"{ config, ... }: { home-manager.users.me = { my.shell.▮theme = 1; }; }":          "Of a user.",
		"{ config, ... }: { home-manager.users.me = { ... }: { my.shell.▮theme = 1; }; }": "Of a user.",
		"{ config, ... }: { home-manager.users.me.my.web.▮port = 1; }":                    "",
		"{ config, ... }: { home-manager.users.me.my.shell.▮all = 1; }":                   "",
		"{ config, ... }: { home-manager.users.me.my.other.▮a = 1; }":                     "",
		"{ config, ... }: { my.web.▮port = 1; }":                                          "Of the system.",
	} {
		if got := o.hoverAt(src); !strings.Contains(got, want) || want == "" && got != "" {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
	}
	if got := o.hoverAt("{ config, ... }: { home-manager.users.me.my.shell.▮theme = 1; }"); !strings.Contains(got, "home-manager.users.me.my.shell.theme") {
		t.Errorf("the title is not the path: %q", got)
	}
	o.run(t, []slotCase{
		{"groups", "{ config, ... }: { home-manager.users.me.my = { ▮ }; }", []string{"shell"}},
		{"first name", "{ config, ... }: { home-manager.users.me.m▮ }", []string{"my"}},
		{"options", "{ config, ... }: { home-manager.users.me.my.shell.▮ }", []string{"theme"}},
		{"system", "{ config, ... }: { my.▮ }", []string{"other", "shell", "web"}},
	})
}

func TestHomeFile(t *testing.T) {
	for path, want := range map[string]bool{
		"modules/home-manager/git.nix": true, "home/me/git.nix": true, "modules/git/hm.nix": true, "hosts/box/home.nix": true,
		"modules/git.nix": false, "homelab/git.nix": false, "home/nixos/git.nix": false, "nixos/home-manager.nix": false,
	} {
		if got := homeFile(path); got != want {
			t.Errorf("%s: got %v", path, got)
		}
	}
}

// A new helper function makes the server read the files that use it, and no others.
func TestOwnOptionsNewHelper(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(root, filepath.FromSlash(name))
		writeFile(t, path, text)
		return path
	}
	lib := write("lib/a.nix", "{ lib }: { }")
	uses := write("uses.nix", `{ myLib, ... }: { options.my.a = myLib.mkFar "Of a."; }`)
	between := write("lib/b.nix", "{ lib }: { mkOther = d: lib.mkOption { }; }")
	other := write("other.nix", `{ lib, ... }: { options.my.b = lib.mkOption { }; }`)
	write("lib/c.nix", "{ lib }: { mkFar = d: lib.my.mkNear d; }")

	keeper := project.NewKeeper(func(project.Change) {})
	defer keeper.Close()
	keeper.Start(root)
	if err := keeper.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	pass := func() *ownPass {
		return &ownPass{ctx: context.Background(), snap: &Snapshot{Disk: keeper.State()}}
	}
	first := pass()
	first.readAll()
	before := maps.Clone(first.files)
	if before[uses] != nil {
		t.Fatal("the helper is known too early")
	}
	writeFile(t, lib, `{ lib }: { mkNear = d: lib.mkOption { description = d; }; }`)
	next := pass()
	next.files, next.makers = first.files, first.makers
	next.readChanged(map[string]bool{lib: true})
	if file := next.files[uses]; file == nil || len(file.result.Options) != 1 || file.result.Options[0].Description != "Of a." {
		t.Errorf("the file that uses the helper has %+v", file)
	}
	if next.files[other] != before[other] || next.files[between] != before[between] {
		t.Error("it read a file that has nothing to do with the helper")
	}
	full := pass()
	full.readAll()
	if got, want := joinOptions(next.files, nil), joinOptions(full.files, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, a full pass has %v", got, want)
	}
}
