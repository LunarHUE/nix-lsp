package mistakes

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// fakeData is a tiny options data set: option path to type.
type fakeData map[string]string

func (d fakeData) Type(path []string) (string, bool) {
	typ, ok := d[strings.Join(path, ".")]
	return typ, ok
}

var testData = fakeData{
	"environment.systemPackages": "list of package",
	"environment.etc":            "attribute set of (submodule)",
	"fonts.packages":             "list of (absolute path or package)",
	"services.sessionPackages":   "list of package with provided sessions",
	"services.extra":             "null or (list of package)",
	"services.fn":                "function that evaluates to a(n) list of package",
	"services.anything":          "list of anything",
	"boot.loader.timeout":        "signed integer",
	"_module.args":               "lazy attribute set of raw value",
}

func parse(t *testing.T, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n := tree.ErrorCount(); n > 0 {
		t.Fatalf("%d syntax errors in:\n%s", n, src)
	}
	return tree
}

func check(t *testing.T, src string) []Finding {
	t.Helper()
	tree := parse(t, src)
	return Check(tree, scopes.Analyze(tree), Options{Module: true, Data: testData})
}

// one asserts that src has exactly one finding, of code and on the text at. An
// empty want asserts that it has no quick fix, any other that the fix gives want
// and that nothing is left to find.
func one(t *testing.T, src, code, at, want string) Finding {
	t.Helper()
	found := check(t, src)
	if len(found) != 1 || found[0].Code != code {
		t.Fatalf("got %+v, want one %s in:\n%s", found, code, src)
	}
	f := found[0]
	tree := parse(t, src)
	start := tree.OffsetAt(f.Range.Start)
	end := tree.OffsetAt(f.Range.End)
	if got := src[start:end]; got != at {
		t.Errorf("finding is on %q, want %q", got, at)
	}
	if f.Message == "" || strings.Contains(f.Message, "\u2014") {
		t.Errorf("bad message %q", f.Message)
	}
	if want == "" {
		if len(f.Edits) > 0 || f.Title != "" {
			t.Errorf("got a quick fix %q %+v, want none in:\n%s", f.Title, f.Edits, src)
		}
		return f
	}
	if len(f.Edits) == 0 || f.Title == "" {
		t.Fatalf("no quick fix in:\n%s", src)
	}
	fixed, ok := applied(src, f.Edits)
	if !ok || fixed != want {
		t.Fatalf("fix gives (%v):\n%s\nwant:\n%s", ok, fixed, want)
	}
	if left := check(t, fixed); len(left) > 0 {
		t.Errorf("the fixed file still has %+v", left)
	}
	return f
}

func none(t *testing.T, sources ...string) {
	t.Helper()
	for _, src := range sources {
		if found := check(t, src); len(found) > 0 {
			t.Errorf("got %q at %+v, want nothing in:\n%s", found[0].Message, found[0].Range, src)
		}
	}
}

func applied(src string, edits []edit.Edit) (string, bool) {
	out, ok := edit.Apply([]byte(src), edits)
	return string(out), ok
}

func TestImportsUsesConfig(t *testing.T) {
	for _, c := range []struct{ src, at string }{
		{`{ config, lib, ... }: { imports = lib.optional config.my.gui ./gui.nix; }`, "config"},
		{`{ config, lib, ... }: { imports = [ ./a.nix ] ++ lib.optionals (config.a && true) [ ./b.nix ]; }`, "config"},
		{`{ config, ... }: { imports = if config.a then [ ./a.nix ] else [ ]; }`, "config"},
		{`{ config, ... }: { imports = [ (if !config.a then ./a.nix else ./b.nix) ]; }`, "config"},
		{`{ config, ... }: { imports = [ ./${config.networking.hostName}.nix ]; }`, "config"},
		{`{ config, ... }: { imports = [ (./hosts + "/${config.networking.hostName}") ]; }`, "config"},
		{`{ config, ... }: { imports = config.my.modules; }`, "config"},
		{`{ config, ... }: { imports = [ config.my.module ]; }`, "config"},
		{`{ config, ... }: { imports = if config ? my then [ ] else [ ]; }`, "config"},
		{`{ config, lib, ... }: let cfg = config.my; in { imports = lib.optional cfg.gui ./gui.nix; }`, "cfg"},
		{`{ config, lib, ... }: with lib; { imports = optional config.my.gui ./gui.nix; }`, "config"},
		{`args@{ config, ... }: { imports = map (x: x) config.list; }`, "config"},
		{`{ modules = [ ({ config, lib, ... }: { imports = lib.optional config.a ./a.nix; }) ]; }`, "config"},
		{`{ config, lib, ... }: { imports = config.a |> (x: x); }`, ""},
	} {
		if c.at == "" {
			none(t, c.src)
			continue
		}
		one(t, c.src, CodeImportsUsesConfig, c.at, "")
	}
	none(t,
		// Nix reads these later, or never.
		`{ config, ... }: { imports = [ (x: { a = config.b; }) ]; }`,
		`{ config, ... }: { imports = [ { a = config.b; } ]; }`,
		`{ config, ... }: { imports = [ (import ./a.nix { inherit config; }) ]; }`,
		`{ config, ... }: { imports = [ (import ./a.nix config.b) ]; }`,
		`{ config, lib, ... }: { imports = [ (lib.mkIf config.a { b = 1; }) ]; }`,
		`{ config, lib, ... }: { imports = lib.optional (false && config.a) ./a.nix; }`,
		`{ config, lib, ... }: { imports = lib.optional false config.a; }`,
		`{ config, ... }: { imports = if true then [ ] else [ config.a ]; }`,
		`{ config, ... }: { imports = with config; [ ./a.nix ]; }`,
		`{ config, ... }: let cfg = config.a; in { imports = [ ./a.nix ]; b = cfg; }`,
		// Another config.
		`{ config, lib, ... }: { imports = let config = { a = true; }; in lib.optional config.a ./a.nix; }`,
		`{ lib, config }: { imports = lib.optional config.a ./a.nix; }`,
		`{ config, ... }: { lib, ... }: { imports = lib.optional config.a ./a.nix; }`,
		`let mk = { config, lib, ... }: { imports = lib.optional config.a ./a.nix; }; in mk { config.a = true; }`,
		`({ config, lib, ... }: { imports = lib.optional config.a ./a.nix; }) { config.a = true; }`,
		// Not a module's imports.
		`{ config, lib, ... }: { a.imports = lib.optional config.a ./a.nix; }`,
		`{ config, lib, ... }: { a = { imports = lib.optional config.a ./a.nix; }; }`,
		`{ config, lib, ... }: let imports = lib.optional config.a ./a.nix; in { a = imports; }`,
		// Safe with specialArgs.
		`{ config, pkgs, lib, ... }: { imports = lib.optional pkgs.stdenv.isLinux ./a.nix; }`,
		// The file's own optional may ignore its argument.
		`{ config, ... }: let optional = a: b: [ ]; in { imports = optional config.a ./a.nix; }`,
		`let config = config; in config`,
		`{ config, ... }: let a = b; b = a; in { imports = [ a ]; }`,
	)
}

func TestMixedModule(t *testing.T) {
	one(t, "{ lib, ... }: {\n  options.my.a = lib.mkOption { };\n  boot.loader.timeout = 1;\n  my.b = 2;\n}",
		CodeMixedModule, "boot",
		"{ lib, ... }: {\n  options.my.a = lib.mkOption { };\n  config.boot.loader.timeout = 1;\n  config.my.b = 2;\n}")
	one(t, "{ config, ... }: {\n  config = { services.a = 1; };\n  boot = { loader = { timeout = 1; }; };\n  imports = [ ];\n}", CodeMixedModule, "boot",
		"{ config, ... }: {\n  config = { services.a = 1; };\n  config.boot = { loader = { timeout = 1; }; };\n  imports = [ ];\n}")
	one(t, `{ lib, ... }: { options.a = lib.mkOption { }; environment.etc.a = 1; }`, CodeMixedModule, "environment",
		`{ lib, ... }: { options.a = lib.mkOption { }; config.environment.etc.a = 1; }`)
	const boot = "boot.loader.timeout = 1; "
	for _, src := range []string{
		`{ config = lib.mkIf true { }; ` + boot + `}`,       // not a plain set
		`{ config = { boot.b = 1; }; ` + boot + `}`,         // may clash
		`{ config = rec { services.b = 1; }; ` + boot + `}`, // merging into rec changes names
		`rec { options = { }; ` + boot + `}`,                // the name may be in use
		`{ options = { }; ` + boot + `inherit x; }`,         // not a binding
		`{ options = { }; ` + boot + `${x} = 1; }`,          // unknown name
		`{ config = { ${x} = 1; }; ` + boot + `}`,           // unknown name
	} {
		one(t, "{ config, lib, x, ... }: "+src, CodeMixedModule, "boot", "")
	}
	none(t,
		`{ boot.a = 1; services.b = 2; }`,
		`{ options = { }; config = { boot.a = 1; }; imports = [ ]; disabledModules = [ ]; meta = { }; freeformType = 1; key = 1; _class = 1; _file = 1; _module.args = { }; }`,
		`{ options = { }; unheardOf = 1; }`,
		`{ a = { options = { }; boot = 1; }; }`,
		`{ outputs = { config = 1; boot = 2; }; }`,
		// Data and other formats that happen to use the same names.
		`{ lib, ... }: { system = "x86_64-linux"; config = { }; boot.loader.timeout = 1; }`,
		`{ options.a = lib.mkOption { }; boot.loader.timeout = 1; }`,
		`{ options = { groups = [ ]; }; boot.loader.timeout = 1; }`,
		`{ config }: { config = { }; boot.loader.timeout = 1; }`,
		`{ config, ... }: { config = { }; boot = "x"; services = { mine = 1; }; }`,
	)
	tree := parse(t, `{ config, ... }: { options = { }; boot.loader.timeout = 1; }`)
	file := scopes.Analyze(tree)
	if got := Check(tree, file, Options{Data: testData}); len(got) > 0 {
		t.Errorf("found %+v in a file that is no module", got)
	}
	if got := Check(tree, file, Options{Module: true}); len(got) > 0 {
		t.Errorf("found %+v without options data", got)
	}
	f := one(t, `{ config, ... }: { options = { }; boot.loader.timeout = 1; services.extra = [ ]; }`, CodeMixedModule, "boot",
		`{ config, ... }: { options = { }; config.boot.loader.timeout = 1; config.services.extra = [ ]; }`)
	if !strings.Contains(f.Message, "`boot` and `services`") {
		t.Errorf("message does not list the names: %s", f.Message)
	}
}

func TestListCallNeedsParens(t *testing.T) {
	list := func(option, items string) string {
		return "{ pkgs, python3, a, ... }: { " + option + " = [ " + items + " ]; }"
	}
	const option = "environment.systemPackages"
	for _, c := range [][2]string{
		{`python3.withPackages (ps: [ ps.a ])`, `(python3.withPackages (ps: [ ps.a ]))`},
		{`pkgs.a.override { b = 1; }`, `(pkgs.a.override { b = 1; })`},
		{`pkgs.a.overrideAttrs (old: { })`, `(pkgs.a.overrideAttrs (old: { }))`},
		{`pkgs.callPackage ./a.nix { }`, `(pkgs.callPackage ./a.nix { })`},
		{`a pkgs.a.override { } a`, `a (pkgs.a.override { }) a`},
	} {
		at := strings.TrimSuffix(strings.TrimPrefix(c[0], "a "), " a")
		one(t, list(option, c[0]), CodeListCallNeedsParens, at, list(option, c[1]))
	}
	for _, option := range []string{"config.environment.systemPackages", "services.sessionPackages", "services.extra", "home.packages"} {
		one(t, list(option, `a.override { }`), CodeListCallNeedsParens, "a.override { }", list(option, `(a.override { })`))
	}
	for _, src := range []string{
		`{ lib, a, ... }: { config = lib.mkIf true { environment.systemPackages = with a; lib.optionals true [ a.override { } ]; }; }`,
		`{ lib, a, ... }: { environment = lib.mkMerge [ { systemPackages = [ a ] ++ [ a.override { } ]; } ]; }`,
	} {
		one(t, src, CodeListCallNeedsParens, "a.override { }", strings.Replace(src, "a.override { }", "(a.override { })", 1))
	}
	none(t,
		list(option, `(python3.withPackages (ps: [ ps.a ]))`),
		list(option, `python3.withPackages a`),
		list(option, `python3.withPackages`),
		list(option, `pkgs.hello { }`),
		list(option, `pkgs.callPackage ./a.nix`),
		list(option, `pkgs.callPackage { }`),
		list(option, `(a.override or a) { }`),
		list("services.anything", `a.override { }`),
		list("services.fn", `a.override { }`),
		list("fonts.packages", `a.override { }`),
		list("unheard.of", `a.override { }`),
		`{ a, ... }: let environment.systemPackages = [ a.override { } ]; in environment`,
		`{ a, f, ... }: { environment.systemPackages = f [ a.override { } ]; }`,
		`{ a, x, ... }: { ${x}.systemPackages = [ a.override { } ]; }`,
		`{ a, ... }: { environment.systemPackages = [ a.override { } ] // { }; }`,
	)
}

func TestOverlaySelfReference(t *testing.T) {
	for _, src := range []string{
		`{ nixpkgs.overlays = [ (final: prev: { firefox = @.firefox.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: { firefox = @.firefox.overrideAttrs (old: { }); }) ]; }`,
		`{ overlays.default = final: prev: { firefox = (@.firefox.override { }); }; }`,
		`{ outputs = { self }: { overlay = final: prev: { firefox = @.firefox.override { }; }; }; }`,
		`{ overlays.a = final: prev: let b = 1; in { firefox = @.firefox.override { }; }; }`,
		`{ overlays.a = final: prev: { firefox = (@.firefox.override { a = 1; }).overrideAttrs { }; }; }`,
	} {
		if strings.Contains(src, ").overrideAttrs") {
			none(t, strings.Replace(src, "@", "final", 1)) // only the direct form is reported
			continue
		}
		one(t, strings.Replace(src, "@", "final", 1), CodeOverlaySelfReference, "final", strings.Replace(src, "@", "prev", 1))
	}
	one(t, `{ overlays = [ (self: super: { a = self.a.override { }; }) ]; }`, CodeOverlaySelfReference, "self",
		`{ overlays = [ (self: super: { a = super.a.override { }; }) ]; }`)
	one(t, `{ overlays = [ (final: prev: let prev = 1; in { a = final.a.override { }; }) ]; }`, CodeOverlaySelfReference, "final", "")
	none(t,
		`{ overlays = [ (final: prev: { a = prev.a.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: { a = final.b.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: { a = final.a; }) ]; }`,
		`{ overlays = [ (final: prev: { a = final.x.a.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: { a.b = final.b.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: { a = { b = final.a.override { }; }; }) ]; }`,
		`{ overlays = [ (final: prev: { a = x: final.a.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: let final = prev; in { a = final.a.override { }; }) ]; }`,
		`{ overlays = [ (final: prev: rec { final = prev; a = final.a.override { }; }) ]; }`,
		`{ other = [ (final: prev: { a = final.a.override { }; }) ]; }`,
		`{ other = final: prev: { a = final.a.override { }; }; }`,
		`let overlays = [ (final: prev: { a = final.a.override { }; }) ]; in overlays`,
		`{ overlays = [ (final: { a = final.a.override { }; }) ]; }`,
		`{ overlays = [ ({ final }: prev: { a = final.a.override { }; }) ]; }`,
		`final: prev: { a = final.a.override { }; }`,
	)
}

func TestSystemdWrongSection(t *testing.T) {
	const code = CodeSystemdWrongSection
	one(t, "{\n  systemd.services.a = {\n    serviceConfig = {\n      Type = \"simple\";\n      StartLimitIntervalSec = 5;\n    };\n  };\n}",
		code, "StartLimitIntervalSec",
		"{\n  systemd.services.a = {\n    serviceConfig = {\n      Type = \"simple\";\n    };\n    unitConfig.StartLimitIntervalSec = 5;\n  };\n}")
	one(t, `{ systemd.services.a.serviceConfig.ConditionPathExists = "/a"; }`, code, "ConditionPathExists",
		`{ systemd.services.a.unitConfig.ConditionPathExists = "/a"; }`)
	one(t, `{ systemd.user.services.a.unitConfig = { ExecStart = "/a"; }; }`, code, "ExecStart",
		`{ systemd.user.services.a.unitConfig = {  }; systemd.user.services.a.serviceConfig.ExecStart = "/a"; }`)
	one(t, `{ systemd.services."a b" = { unitConfig = { }; serviceConfig.ConditionUser = "a"; }; }`, code, "ConditionUser",
		`{ systemd.services."a b" = { unitConfig = { }; unitConfig.ConditionUser = "a"; }; }`)

	for _, c := range []struct{ body, key, says string }{
		{`serviceConfig.After = "b"`, "After", "`after`"},
		{`serviceConfig.WantedBy = "b"`, "WantedBy", "`wantedBy`"},
		{`serviceConfig.OnCalendar = "daily"`, "OnCalendar", "`timerConfig`"},
		{`serviceConfig.ListenStream = "80"`, "ListenStream", "`socketConfig`"},
		// The target already has the key, or may have it.
		{`unitConfig.ConditionUser = "b"; serviceConfig.ConditionUser = "a"`, "ConditionUser", "`unitConfig`"},
		{`unitConfig = f { }; serviceConfig.ConditionUser = "a"`, "ConditionUser", "`unitConfig`"},
		{`unitConfig = rec { }; serviceConfig.ConditionUser = "a"`, "ConditionUser", "`unitConfig`"},
		{`unitConfig = { ${f} = 1; }; serviceConfig.ConditionUser = "a"`, "ConditionUser", "`unitConfig`"},
		// No plain place to move it from.
		{`serviceConfig = rec { ConditionUser = "a"; }`, "ConditionUser", "`unitConfig`"},
		{`serviceConfig = lib.mkIf f { ConditionUser = "a"; }`, "ConditionUser", "`unitConfig`"},
		{`serviceConfig = f // { ConditionUser = "a"; }`, "ConditionUser", "`unitConfig`"},
	} {
		f := one(t, `{ lib, f, ... }: { systemd.services.x = { `+c.body+`; }; }`, code, c.key, "")
		if !strings.Contains(f.Message, c.says) {
			t.Errorf("%s: message does not say %s: %s", c.body, c.says, f.Message)
		}
	}
	none(t,
		`{ systemd.services.a.serviceConfig = { ExecStart = "/a"; Restart = "always"; MemoryMax = "1G"; }; }`,
		`{ systemd.services.a.unitConfig = { ConditionUser = "a"; After = "b"; StartLimitIntervalSec = 1; }; }`,
		// systemd still accepts these in [Service], for old units.
		`{ systemd.services.a.serviceConfig = { StartLimitBurst = 5; StartLimitInterval = 5; StartLimitAction = "none"; FailureAction = "none"; RebootArgument = ""; }; }`,
		`{ systemd.services.a.serviceConfig = { Unheard = 1; X-ConditionUser = 1; conditionUser = 1; }; }`,
		`{ systemd.sockets.a.serviceConfig.ConditionUser = "a"; }`,
		`{ systemd.timers.a.timerConfig.OnCalendar = "daily"; }`,
		`{ other.services.a.serviceConfig.ConditionUser = "a"; }`,
		`{ x, ... }: { systemd.${x}.a.serviceConfig.ConditionUser = "a"; }`,
		`{ systemd.services.a.serviceConfig.Environment = { ConditionUser = "a"; }; }`,
		`{ f, ... }: { systemd.services.a.serviceConfig = f { ConditionUser = "a"; }; }`,
		`{ f, ... }: { systemd.services.a.serviceConfig = { ConditionUser = "a"; } // f; }`,
		`let systemd.services.a.serviceConfig.ConditionUser = "a"; in systemd`,
	)
}

func TestUnknownSystemdSetting(t *testing.T) {
	const code = CodeUnknownSystemdSetting
	f := one(t, "{\n  systemd.services.a = {\n    serviceConfig = {\n      ProtectKernelTunable = true;\n    };\n  };\n}",
		code, "ProtectKernelTunable",
		"{\n  systemd.services.a = {\n    serviceConfig = {\n      ProtectKernelTunables = true;\n    };\n  };\n}")
	if want := "systemd has no setting ProtectKernelTunable, so it ignores this; did you mean ProtectKernelTunables?"; f.Message != want {
		t.Errorf("message = %q, want %q", f.Message, want)
	}
	if f.Severity != syntax.SeverityWarning || f.Title != "Change to 'ProtectKernelTunables'" {
		t.Errorf("got %+v", f)
	}
	for _, c := range []struct{ before, wrong, after, right string }{
		{"{ systemd.services.a.serviceConfig.", "Restrat", ` = "always"; }`, "Restart"},
		{"{ systemd.services.a.serviceConfig = { \"", "Restrat", `" = "always"; }; }`, "Restart"},
		{"{ systemd.user.services.a.unitConfig.", "ConditionUsr", " = 1; }", "ConditionUser"},
		{"{ systemd.timers.a.timerConfig = { ", "OnCalender", ` = "daily"; }; }`, "OnCalendar"},
		{"{ systemd.sockets.a.socketConfig.", "ListenStreams", " = 1; }", "ListenStream"},
		{"{ systemd.paths.a.pathConfig.", "PathExist", ` = "/a"; }`, "PathExists"},
		{"{ systemd.slices.a.sliceConfig.", "MemoryMx", " = 1; }", "MemoryMax"},
		{"{ systemd.targets.a.unitConfig.", "StopWhenUneeded", " = true; }", "StopWhenUnneeded"},
		{"{ systemd.mounts = [ { mountConfig.", "LazyUnmout", " = true; } ]; }", "LazyUnmount"},
		{"{ systemd.automounts = lib.mkIf x [ { automountConfig = { ", "TimeoutIdleSecs", " = 1; }; } ]; }", "TimeoutIdleSec"},
		{"{ boot.initrd.systemd.services.a.serviceConfig.", "ExecStrat", ` = "/a"; }`, "ExecStart"},
		{"{ config.systemd.services.a.serviceConfig.", "ExecStrat", ` = "/a"; }`, "ExecStart"},
		{"{ containers.a.config = { systemd.services.a.serviceConfig.", "ExecStrat", ` = "/a"; }; }`, "ExecStart"},
		{"{ nodes.machine.systemd.services.a.serviceConfig.", "ExecStrat", ` = "/a"; }`, "ExecStart"},
		{"{ config, lib, ... }: { config = lib.mkIf config.a { systemd.services.a.serviceConfig = b // { ", "ExecStrat", ` = "/a"; }; }; }`, "ExecStart"},
		{"{ systemd.services.a.serviceConfig = lib.mkMerge [ { ", "ExecStrat", ` = "/a"; } ]; }`, "ExecStart"},
	} {
		at := c.wrong
		if strings.HasSuffix(c.before, `"`) {
			at = `"` + at + `"`
			one(t, c.before+c.wrong+c.after, code, at, c.before[:len(c.before)-1]+c.right+c.after[1:])
			continue
		}
		one(t, c.before+c.wrong+c.after, code, at, c.before+c.right+c.after)
	}
	// The right name is there already, or something else may use the wrong one.
	one(t, `{ systemd.services.a.serviceConfig = { Restrat = 1; Restart = 2; }; }`, code, "Restrat", "")
	one(t, `{ systemd.services.a = { serviceConfig.Restrat = 1; serviceConfig.Restart = 2; }; }`, code, "Restrat", "")
	one(t, `{ systemd.services.a.serviceConfig = { Restrat = 1; }; systemd.services.a.serviceConfig.Restart = 2; }`, code, "Restrat", "")
	one(t, `{ systemd.services.a.serviceConfig = rec { Restrat = 1; }; }`, code, "Restrat", "")
	none(t,
		`{ systemd.services.a.serviceConfig = { X-Restrat = 1; X-ExecStart = 1; "X-Restar" = 1; }; }`,
		`{ systemd.services.a.serviceConfig = { MemoryLimit = "1G"; CPUShares = 1; StartLimitInterval = 1; BlockIOWeight = 1; PermissionsStartOnly = true; }; }`,
		`{ systemd.services.a.unitConfig = { BindTo = 1; RequiresOverridable = 1; }; }`,
		`{ systemd.services.a.serviceConfig = { Unheard = 1; MemoryLimits = 1; }; }`,
		// A value is never the subject.
		`{ systemd.services.a.serviceConfig = { Restart = "on-failur"; ProtectSystem = "stric"; Type = 5; }; }`,
		// Not certainly the config of a unit.
		`{ services.a.serviceConfig.Restrat = 1; }`,
		`{ my.systemd.services.a.serviceConfig.Restrat = 1; }`,
		`{ launchd.daemons.a.serviceConfig.Restrat = 1; }`,
		`{ virtualisation.quadlet.containers.a.serviceConfig.Restrat = 1; }`,
		`{ virtualisation.quadlet.containers.a = { serviceConfig = { Restrat = 1; }; unitConfig.Descriptio = 1; }; }`,
		`{ systemd.user.services.a.Service.Restrat = 1; }`,
		`{ serviceConfig.Restrat = 1; }`,
		`{ x, ... }: { serviceConfig = { Restrat = 1; }; }`,
		`{ systemd.services = lib.mapAttrs (n: v: { serviceConfig.Restrat = 1; }) x; }`,
		`{ systemd.services = [ { serviceConfig.Restrat = 1; } ]; }`,
		`{ my.mounts = [ { mountConfig.LazyUnmout = 1; } ]; }`,
		`{ systemd.mounts = f [ { mountConfig.LazyUnmout = 1; } ]; }`,
		`{ systemd.timers.a.serviceConfig.Restrat = 1; }`,
		`{ systemd.services.a.serviceConfig.Environment.Restrat = 1; }`,
		`{ systemd.services.a.environment.Restrat = 1; }`,
		`{ systemd.services.serviceConfig.Restrat = 1; }`,
		// Computed names and values.
		`{ x, ... }: { systemd.services.a.serviceConfig.${x} = 1; }`,
		`{ x, ... }: { systemd.services.a.serviceConfig."Restra${x}" = 1; }`,
		`{ x, ... }: { systemd.services.a.${x}.Restrat = 1; }`,
		`{ f, ... }: { systemd.services.a.serviceConfig = f { Restrat = 1; }; }`,
		`{ f, ... }: { systemd.services.a.serviceConfig = builtins.removeAttrs { Restrat = 1; } [ "Restrat" ]; }`,
		`let systemd.services.a.serviceConfig.Restrat = 1; in systemd`,
	)
}

func TestFileRefs(t *testing.T) {
	refs := func(src string) string {
		var out []string
		for _, ref := range FileRefs(parse(t, src)) {
			out = append(out, ref.Literal)
		}
		return strings.Join(out, " ")
	}
	for src, want := range map[string]string{
		`{ a = builtins.readFile ./motd.txt; }`:                               "./motd.txt",
		`{ a = readFile (../motd.txt); }`:                                     "../motd.txt",
		`{ a = "x ${builtins.readFile ./in-string.txt}"; }`:                   "./in-string.txt",
		`{ a = ./piped |> builtins.readFile; }`:                               "./piped",
		`{ src = ./file; }`:                                                   "./file",
		`{ home.file.a.source = ./file; }`:                                    "./file",
		`{ patches = [ ./a.patch (./b.patch) ]; }`:                            "./a.patch ./b.patch",
		`{ patches = (old.patches or [ ]) ++ [ ./a.patch ]; }`:                "./a.patch",
		`{ src = ./a; b = builtins.pathExists ./a; }`:                         "",
		`{ b = if builtins.pathExists ./a then readFile ./a else 1; }`:        "",
		`{ src = ./${x}.txt; a = readFile ./b/${x}; }`:                        "",
		`{ src = /etc/file; a = readFile ~/file; b = readFile <nixpkgs/x>; }`: "",
		`{ src = f ./a; other = ./b; imports = [ ./c.nix ]; }`:                "",
		`{ patches = f [ ./a.patch ]; list = [ ./b ]; src = [ ./c ]; }`:       "",
		`{ patches = ./a; a = readFile "./b"; }`:                              "",
	} {
		if got := refs(src); got != want {
			t.Errorf("got %q, want %q in %s", got, want, src)
		}
		tree := parse(t, src)
		for at := range len(src) + 1 {
			outside := func(ref imports.Ref) bool {
				return at < tree.OffsetAt(ref.Range.Start) || tree.OffsetAt(ref.Range.End) < at
			}
			near := slices.DeleteFunc(FileRefsNear(tree, at, at), outside)
			if all := slices.DeleteFunc(FileRefs(tree), outside); !slices.Equal(near, all) {
				t.Errorf("got %v at %d, want %v in %s", near, at, all, src)
			}
		}
	}
	if got := FileRefs(nil); got != nil {
		t.Errorf("got %v for no tree", got)
	}
	src := `{ src = ./file; }`
	want := imports.Ref{Literal: "./file", Range: syntax.Range{Start: syntax.Position{Character: 8}, End: syntax.Position{Character: 14}}}
	if got := FileRefs(parse(t, src)); len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestStateVersionHover(t *testing.T) {
	for _, path := range []string{"system.stateVersion", "home.stateVersion"} {
		text, ok := StateVersionHover(strings.Split(path, "."))
		if !ok || !strings.Contains(text, "first") || !strings.Contains(text, "unchanged") {
			t.Errorf("%s: %q, %v", path, text, ok)
		}
	}
	for _, path := range []string{"stateVersion", "system.stateVersion.x", "system.name", ""} {
		if _, ok := StateVersionHover(strings.Split(path, ".")); ok {
			t.Errorf("%q has a text", path)
		}
	}
}

func TestBrokenFiles(t *testing.T) {
	for _, src := range []string{"", "{", "{ imports = ", "{ config, ... }: { imports = [ config", "{ systemd.services.a.serviceConfig.ConditionUser = ; }",
		"{ overlays = [ (final: prev: { a = final.a.override", "{ options = ; boot = ", "{ patches = [ ./a"} {
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		Check(tree, scopes.Analyze(tree), Options{Module: true, Data: testData})
		FileRefs(tree)
	}
	if got := Check(nil, nil, Options{}); got != nil {
		t.Errorf("got %v for no tree", got)
	}
}

// TestWorkGrowsWithTheFile counts the nodes looked at, which is exact where time
// is not. Each snippet repeats a shape that sends some check climbing.
func TestWorkGrowsWithTheFile(t *testing.T) {
	const n = 300
	repeat := strings.Repeat
	shapes := map[string]func(n int) string{
		"systemd keys in one set": func(n int) string {
			return "{ systemd.services.a.serviceConfig = { " + numbered("ConditionUser = \"%\"; ", n) + "}; }"
		},
		"systemd services": func(n int) string {
			return "{ " + numbered("systemd.services.a%.serviceConfig.ConditionUser = 1; ", n) + "}"
		},
		"nested sets": func(n int) string { return repeat("{ A.B.C.D.ExecStart = ", n) + "1" + repeat("; }", n) },
		"nested lists": func(n int) string {
			return "{ patches = " + repeat("[ a.override { } ", n) + "./a" + repeat("]", n) + "; }"
		},
		"nested parens": func(n int) string { return "{ patches = " + repeat("(", n) + "./a" + repeat(")", n) + "; }" },
		"overlays": func(n int) string {
			return "{ overlays = [ " + repeat("(final: prev: { a = final.a.override { }; }) ", n) + "]; }"
		},
		"nested overlays": func(n int) string { return repeat("final: prev: { a = ", n) + "1" + repeat("; }", n) },
		"imports list":    func(n int) string { return "{ config, ... }: { imports = [ " + repeat("(f config.a) ", n) + "]; }" },
		"imports joined":  func(n int) string { return "{ config, ... }: { imports = [ ]" + repeat(" ++ [ a ]", n) + "; }" },
		"nested imports": func(n int) string {
			return repeat("{ config, ... }: { imports = [ (", n) + "1" + repeat(") ]; }", n)
		},
		"let chain": func(n int) string {
			return "{ config, ... }: let " + numbered("a% = config; b% = a%; ", n) + "in { imports = [ " + numbered("b% ", n) + "]; }"
		},
		"long call": func(n int) string { return "{ config, ... }: { imports = f" + repeat(" a", n) + "; }" },
		"packages":  func(n int) string { return "{ environment.systemPackages = [ " + repeat("a.override { } ", n) + "]; }" },
		"deep strays": func(n int) string {
			return "{ config, ... }: { options = { }; services = { " + numbered("k% = { a.b.c = 1; }; ", n) + "}; }"
		},
		"stray keys": func(n int) string {
			return "{ config, ... }: { options = { }; boot.loader.timeout = 1; " + numbered("k% = 1; ", n) + "}"
		},
	}
	work := func(src string) int {
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		c := newChecker(scopes.Analyze(tree), Options{Module: true, Data: testData})
		c.run(tree)
		_, steps := fileRefs(tree, 0, math.MaxInt)
		return c.steps + steps
	}
	for name, shape := range shapes {
		small, large := work(shape(n)), work(shape(2*n))
		if ratio := float64(large) / float64(small); ratio > 2.2 {
			t.Errorf("%s: twice the file is %.2f times the work (%d, %d)", name, ratio, small, large)
		}
	}
}

// numbered repeats text n times with the count in place of each percent sign.
func numbered(text string, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.ReplaceAll(text, "%", fmt.Sprintf("%04d", i)))
	}
	return b.String()
}
