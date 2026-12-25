package scriptpath

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t *testing.T, src string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Root().HasError() {
		t.Fatalf("syntax error in %s", src)
	}
	return tree, scopes.Analyze(tree)
}

// missing returns the commands that Check reports.
func missing(t *testing.T, src string) (names []string) {
	t.Helper()
	tree, file := parse(t, src)
	for _, m := range Check(tree, file, "/a.nix") {
		for _, f := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, m.Findings) {
			names = append(names, src[tree.OffsetAt(f.Range.Start):tree.OffsetAt(f.Range.End)])
			if f.Code != CodeMissingCommand {
				t.Errorf("code %s", f.Code)
			}
		}
	}
	return names
}

func service(settings string) string {
	return "{ config, lib, pkgs, ... }: { systemd.services.x = { " + settings + " }; }"
}

func TestMissing(t *testing.T) {
	for src, want := range map[string]string{
		service(`script = ''curl x; ls; systemctl y; sed z; find; grep a'';`):                                                                         "curl",
		service(`path = [ pkgs.curl ]; script = ''curl x; jq y'';`):                                                                                   "jq",
		service(`path = with pkgs; [ curl jq ]; script = ''curl x; jq y'';`):                                                                          "",
		service(`path = [ pkgs.curl ] ++ (with pkgs; [ jq ]); script = ''curl x | jq; rsync'';`):                                                      "rsync",
		service(`path = [ pkgs.curl ] ++ lib.optional config.x pkgs.jq ++ lib.optionals config.y [ pkgs.rsync ]; script = ''curl; jq; rsync; git'';`): "git",
		service(`path = lib.mkIf config.x [ pkgs.jq ]; script = ''jq; git'';`):                                                                        "git",
		service(`enableDefaultPath = false; script = ''ls; echo'';`):                                                                                  "ls",
		service(`path = [ pkgs.systemd ]; script = ''systemctl; journalctl; systemctk x'';`):                                                          "systemctk",
		service(`serviceConfig.ExecStart = "/x"; preStart = ''jq'';`):                                                                                 "jq",
		service(`serviceConfig = { Type = "oneshot"; }; environment.X = "1"; script = ''jq'';`):                                                       "jq",
		service(`path = deps; script = ''jq'';`):                                                                                                      "",
		`{ pkgs, ... }: let deps = [ pkgs.jq ]; in { systemd.services.x = { path = deps; script = ''jq; git''; }; }`:                                  "git",
		`{ pkgs, ... }: { systemd.services.x.script = ''jq; git''; systemd.services.x.path = [ pkgs.jq ]; }`:                                          "git",
		`{ pkgs, ... }: { systemd = { services = { x = { script = ''jq''; }; }; }; }`:                                                                 "jq",
		`{ pkgs, ... }: { systemd.user.services.x.script = ''jq''; }`:                                                                                 "jq",
		`{ pkgs, lib, config, ... }: { config = lib.mkIf config.y { systemd.services."a@" = { script = ''jq''; }; }; }`:                               "jq",
		`{ pkgs, ... }: pkgs.writeShellApplication { name = "x"; inheritPath = false; runtimeInputs = [ pkgs.jq ]; text = ''jq; ls''; }`:              "ls",
		`{ pkgs, ... }: pkgs.writeShellApplication { name = "x"; inheritPath = false; text = ''ls''; }`:                                               "ls",
	} {
		if got := strings.Join(missing(t, src), " "); got != want {
			t.Errorf("missing %q, want %q in\n%s", got, want, src)
		}
	}
}

// Each of these leaves a doubt.
func TestSilent(t *testing.T) {
	for _, src := range []string{
		// The service is one of another module, which can have a path of its own.
		service(`script = lib.mkForce ''jq'';`),
		service(`script = lib.mkIf config.y (lib.mkForce ''jq'');`),
		service(`script = lib.mkAfter ''jq'';`),
		service(`script = lib.mkBefore ''jq'';`),
		service(`preStart = ''jq''; serviceConfig.ExecStart = lib.mkIf config.y (lib.mkForce "/x");`),
		service(`preStart = ''jq''; serviceConfig = lib.mkForce { ExecStart = "/x"; };`),
		service(`path = lib.mkIf config.y (lib.mkForce [ pkgs.curl ]); script = ''jq'';`),
		// The caller's PATH is there too.
		`{ pkgs, ... }: pkgs.writeShellApplication { name = "x"; runtimeInputs = [ pkgs.jq ]; text = ''ls''; }`,
		`{ pkgs, x, ... }: pkgs.writeShellApplication { name = "x"; inheritPath = x; text = ''ls''; }`,
		`{ pkgs, inheritPath, ... }: pkgs.writeShellApplication { inherit inheritPath; name = "x"; text = ''ls''; }`,
		`{ pkgs, runtimeInputs, ... }: pkgs.writeShellApplication { inherit runtimeInputs; inheritPath = false; name = "x"; text = ''ls''; }`,
		// The list has something that is not a plain package.
		service(`path = [ config.x.package ]; script = ''jq'';`),
		service(`path = [ (pkgs.curl.override { }) ]; script = ''jq'';`),
		service(`path = [ (pkgs.python3.withPackages (p: [ ])) ]; script = ''jq'';`),
		service(`path = [ pkgs.curl.dev ]; script = ''jq'';`),
		service(`path = [ "/run/wrappers" ]; script = ''jq'';`),
		service(`path = [ pkgs.someThingNew ]; script = ''jq'';`),
		service(`path = [ pkgs.curl ] ++ config.x; script = ''jq'';`),
		service(`path = map f [ pkgs.curl ]; script = ''jq'';`),
		service(`path = if config.x then [ pkgs.curl ] else config.y; script = ''jq'';`),
		service(`path = lib.mkForce [ pkgs.curl ]; script = ''jq'';`),
		`{ pkgs, curl, ... }: { systemd.services.x = { path = [ curl ]; script = ''jq''; }; }`,
		// Something else sets PATH or may do so.
		service(`environment.PATH = lib.mkForce "/x"; script = ''jq'';`),
		service(`environment = config.y; script = ''jq'';`),
		service(`environment = { PATH = "x"; }; script = ''jq'';`),
		service(`environment = { ${x} = "x"; }; script = ''jq'';`),
		service(`serviceConfig.Environment = "PATH=/x"; script = ''jq'';`),
		service(`serviceConfig = { EnvironmentFile = "/x"; }; script = ''jq'';`),
		service(`serviceConfig = config.y; script = ''jq'';`),
		service(`enableDefaultPath = config.x; script = ''jq'';`),
		service(`inherit path; script = ''jq'';`),
		service(`imports = [ ./x.nix ]; script = ''jq'';`),
		service(`${x} = 1; script = ''jq'';`),
		// Another definition in the same file.
		`{ pkgs, y, ... }: { systemd.services.x.script = ''jq''; systemd.services.${y}.path = [ pkgs.jq ]; }`,
		`{ pkgs, y, ... }: { systemd.services.x.script = ''jq''; systemd.services = y; }`,
		`{ pkgs, y, ... }: { systemd.services = y // { x.script = ''jq''; }; }`,
		`{ pkgs, y, ... }: { systemd.services = { x = y // { script = ''jq''; }; }; }`,
		`{ pkgs, y, lib, ... }: lib.mkMerge [ { systemd.services.x.script = ''jq''; } { systemd = y; } ]`,
		`{ pkgs, y, lib, ... }: lib.mkMerge [ { systemd.services.x.script = ''jq''; } { systemd.services.x.script = ''jq() { :; }''; } ]`,
		// It can be a service of nixpkgs.
		service(`preStart = ''jq'';`),
		service(`preStart = ''jq''; serviceConfig.ExecStart = lib.mkForce "/x";`),
		// Not a service of NixOS.
		`{ pkgs, ... }: { my.systemd.services.x.script = ''jq''; }`,
		`{ pkgs, ... }: { boot.initrd.systemd.services.x.script = ''jq''; }`,
		// The script.
		service(`script = ''command -v jq && jq'';`),
		service(`script = ''jq || true'';`),
		service(`script = ''jq() { :; }; jq'';`),
		service(`script = ''. ./x; jq'';`),
		service(`script = ''PATH=$PATH:/x; jq'';`),
		service("script = ''\n  ${config.x}\n  jq\n'';"),
		service("script = ''\n  #!/usr/bin/env python3\n  jq\n'';"),
		// No sign that it is anywhere else.
		service(`script = ''my-own-thing; qx'';`),
	} {
		if got := missing(t, src); len(got) > 0 {
			t.Errorf("reports %q in\n%s", got, src)
		}
	}
}

func TestMessage(t *testing.T) {
	for src, want := range map[string]string{
		service(`script = ''arping x'';`):                                                "no package in `path`, or among those that NixOS adds, has the command `arping`; `iputils` has it",
		service(`enableDefaultPath = false; path = [ pkgs.jq ]; script = ''arping x'';`): "no package in `path` has the command `arping`; `iputils` has it",
		service(`script = ''systemclt x'';`):                                             "no package in `path`, or among those that NixOS adds, has the command `systemclt`; did you mean `systemctl`?",
	} {
		tree, file := parse(t, src)
		found := Check(tree, file, "/a.nix")
		if len(found) != 1 || len(found[0].Findings) != 1 {
			t.Errorf("found %+v in %s", found, src)
			continue
		}
		got := diag.Publish(tree, func() *diag.Guards { return nil }, found[0].Findings)
		if len(got) != 1 || got[0].Message != want {
			t.Errorf("got %+v, want %s", got, want)
		}
	}
}

// from describes the command that is marked with a | in front of it.
func from(t *testing.T, src string) string {
	t.Helper()
	at := strings.Index(src, "¦")
	src = src[:at] + src[at+len("¦"):]
	tree, file := parse(t, src)
	s, ok := At(tree, file, tree.PositionAt(at))
	if !ok {
		return ""
	}
	where := "added"
	if !s.Added {
		where = src[tree.OffsetAt(s.Listed.Start):tree.OffsetAt(s.Listed.End)]
	}
	return fmt.Sprint(s.Command, " ", s.Package, " ", s.Option, " ", where, " ", s.First)
}

func TestAt(t *testing.T) {
	app := func(settings string) string {
		return "{ pkgs, x, jq, ... }: pkgs.writeShellApplication { name = \"x\"; " + settings + " }"
	}
	for src, want := range map[string]string{
		app(`runtimeInputs = with pkgs; [ jq iputils ]; text = ''echo; ¦arping x'';`):   "arping iputils runtimeInputs iputils true",
		app(`runtimeInputs = [ pkgs.iputils ]; text = ''x=$(sudo y; ¦arping x)'';`):     "arping iputils runtimeInputs pkgs.iputils true",
		app(`runtimeInputs = [ x pkgs.iputils ]; text = ''¦arping x'';`):                "arping iputils runtimeInputs pkgs.iputils false",
		app(`runtimeInputs = [ jq ]; text = ''¦jq'';`):                                  "jq jq runtimeInputs jq true",
		app(`runtimeInputs = [ pkgs.util-linux pkgs.procps ]; text = ''env ¦kill'';`):   "",
		app(`runtimeInputs = [ pkgs.procps pkgs.toybox ]; text = ''¦ps'';`):             "ps procps runtimeInputs pkgs.procps true",
		app(`runtimeInputs = [ pkgs.jq ]; text = ''¦ls'';`):                             "",
		app(`runtimeInputs = [ pkgs.jq ]; text = ''echo ¦jq'';`):                        "",
		app(`runtimeInputs = [ pkgs.jq ]; text = ''jq() { :; }; ¦jq'';`):                "",
		app(`runtimeInputs = [ pkgs.jq ]; text = ''PATH=/x; ¦jq'';`):                    "",
		app(`runtimeInputs = [ pkgs.jq ]; text = ''jq || ¦jq'';`):                       "jq jq runtimeInputs pkgs.jq true",
		app(`runtimeInputs = [ pkgs.¦jq ]; text = ''jq'';`):                             "",
		service(`path = [ pkgs.jq ]; script = ''¦grep'';`):                              "grep gnugrep path added true",
		service(`path = [ config.y ]; script = ''¦grep'';`):                             "grep gnugrep path added false",
		service(`path = [ config.y pkgs.jq ]; preStart = ''¦jq'';`):                     "jq jq path pkgs.jq false",
		service(`path = lib.mkForce [ pkgs.jq ]; script = ''¦grep'';`):                  "",
		`{ pkgs, ... }: { my.services.x = { path = [ pkgs.jq ]; script = ''¦jq''; }; }`: "",
	} {
		if got := from(t, src); got != want {
			t.Errorf("got %q, want %q for\n%s", got, want, src)
		}
	}
}

func TestAnswers(t *testing.T) {
	question := func(src string) Question {
		tree, file := parse(t, src)
		found := Check(tree, file, "/a.nix")
		if len(found) != 1 {
			t.Fatalf("found %+v in %s", found, src)
		}
		return found[0].Question
	}
	q := question(service(`path = [ pkgs.curl ]; script = ''jq'';`))
	app := question(`{ pkgs, ... }: pkgs.writeShellApplication { inheritPath = false; runtimeInputs = [ pkgs.curl ]; text = ''jq''; }`)
	if got, ok := AsQuestion(string(q)); !ok || got != q {
		t.Errorf("%q is no question", q)
	}
	if _, ok := AsQuestion("jq"); ok {
		t.Error("a name is a question")
	}
	for _, c := range []struct {
		src      string
		service  bool // may change the service
		packages bool // may change the package
	}{
		{service(`description = "x";`), false, false},
		{service(`serviceConfig.Type = "x"; environment.Y = "x";`), false, false},
		{service(`path = [ ];`), true, false},
		{service(`script = "";`), true, false},
		{`{ systemd.services.y.path = [ ]; }`, false, false},
		{`{ systemd.services."y-${z}".path = [ ]; }`, false, false},
		{`{ systemd.services."${z}".path = [ ]; }`, true, false},
		{`{ systemd.services = lib.mapAttrs (n: v: { path = [ ]; }) z; }`, true, false},
		{`{ systemd.services = lib.mapAttrs (n: v: { wants = [ ]; }) z; }`, false, false},
		{`{ systemd.services = lib.genAttrs z (n: { wants = [ ]; }); }`, false, false},
		{`{ systemd.services = lib.genAttrs z f; }`, true, false},
		{`{ systemd.services = lib.genAttrs [ "y" "z" ] f; }`, false, false},
		{`{ systemd.services = lib.genAttrs [ "y" "x" ] f; }`, true, false},
		{`{ systemd.services = lib.genAttrs [ "y" z ] f; }`, true, false},
		{`{ systemd.services = lib.genAttrs [ "y" "x" ] (n: { wants = [ ]; }); }`, false, false},
		{`{ systemd.services = lib.genAttrs z (n: { serviceConfig.ExecStart = n; }); }`, false, false},
		{`{ options.systemd.services = lib.mkOption { }; }`, false, false},
		{`{ options = { systemd = attrs; }; }`, false, false},
		{`{ options.x = 1; config.systemd.services = z; }`, true, false},
		{`{ systemd.services = import ./x.nix; }`, true, false},
		{`{ systemd = { user = { services = z; }; }; }`, true, false},
		{`{ systemd.timers = z; services.x = y; }`, false, false},
		{`{ systemd.defaultPath = [ ]; }`, true, false},
		{`{ options.systemd.defaultPath = lib.mkOption { }; }`, false, false},
		{`final: prev: { curl = 1; }`, true, true},
		{`{ nixpkgs.overlays = [ (self: super: { curl = 1; }) ]; }`, true, true},
		{`{ nixpkgs.config.packageOverrides = pkgs: { curl = 1; }; }`, true, true},
		{`final: prev: { x = { curl = 1; }; git = 1; }`, false, false},
		{`prev: { curl = 1; }`, false, false},
	} {
		tree, file := parse(t, c.src)
		a := AnswersOf(tree, file)
		if got := a.Affects(q, "/b.nix"); got != c.service {
			t.Errorf("affects the service: %v in %s", got, c.src)
		}
		if got := a.Affects(app, "/b.nix"); got != c.packages {
			t.Errorf("affects the package: %v in %s", got, c.src)
		}
		if a.Affects(q, "/a.nix") && !c.packages && !a.defaults {
			t.Errorf("the file of the script affects itself in %s", c.src)
		}
		if (c.service || c.packages) && !MayAnswer([]byte(c.src)) {
			t.Errorf("no answer from %s", c.src)
		}
	}
	if !Unread.Affects(q, "/b.nix") || (*Answers)(nil).Affects(q, "/b.nix") {
		t.Error("wrong answer from a file that is not read")
	}
}

// Any code must end quickly and without a panic.
func FuzzCheck(f *testing.F) {
	for _, seed := range []string{
		service(`path = with pkgs; [ jq ] ++ lib.optional x y; script = ''jq | ${x} ls'';`),
		`{ systemd = { services = { "a${b}" = { inherit path; }; }; }; }`,
		`let x = x; in { systemd.services = x; }`,
		`{ systemd.services.x = { path = p; script = ''jq''; }; }`,
		`{0systemd =0{0services = {" =0;; }; }`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Skip()
		}
		file := scopes.Analyze(tree)
		AnswersOf(tree, file)
		Check(tree, file, "/a.nix")
		for i := 0; i < len(src); i += 1 + len(src)/20 {
			At(tree, file, tree.PositionAt(i))
		}
	})
}

func TestApplies(t *testing.T) {
	for src, want := range map[string]bool{
		service(""): true, "writeShellApplication": true, "{ systemd.timers = 1; }": false, "": false,
	} {
		if Applies([]byte(src)) != want {
			t.Errorf("Applies(%q) = %v", src, !want)
		}
	}
}
