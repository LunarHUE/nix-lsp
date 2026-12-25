package units

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func extract(t *testing.T, source string) *File {
	t.Helper()
	tree, err := syntax.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Root().HasError() {
		t.Fatalf("%s has a syntax error", source)
	}
	return Extract(tree, scopes.Analyze(tree))
}

// textAt returns the source in r, which is on one line.
func textAt(source string, r syntax.Range) string {
	return strings.Split(source, "\n")[r.Start.Line][r.Start.Character:r.End.Character]
}

func TestDefinitions(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"dotted", `{ systemd.services.a.enable = true; }`, "system a.service"},
		{"quoted", `{ "systemd".services.a = { }; }`, "system a.service"},
		{"twice in one set", `{ a = { systemd.services.a = { }; }; b = { systemd.services.b = { }; systemd.services.c = { }; }; }`, "system a.service, system b.service, system c.service"},
		{"nested", `{ systemd = { services = { a = { }; "b@" = { }; }; timers.c = { }; }; }`, "system a.service, system b@.service, system c.timer"},
		{"every group", `{ systemd = { sockets.a = {}; paths.a = {}; targets.a = {}; slices.a = {}; network.networks.a = {}; tmpfiles.settings.a = {}; }; }`,
			"system a.path, system a.slice, system a.socket, system a.target"},
		{"managers", `{ systemd.user.services.a = {}; boot.initrd.systemd.services.b = {}; boot = { initrd = { systemd.targets.c = {}; }; }; }`,
			"initrd b.service, initrd c.target, user a.service"},
		{"wrapped", `{ config = lib.mkIf x (lib.mkMerge [ { systemd.services = lib.mkIf y { a = lib.mkForce {}; }; } ]); }`, "system a.service"},
		{"merged", `{ systemd.services = { a = {}; } // lib.optionalAttrs x { b = {}; } // (if y then { c = {}; } else { }); }`, "system a.service, system b.service, system c.service"},
		{"variable", `let units = { a = {}; }; in { systemd.services = units; }`, "system a.service"},
		{"genAttrs", `let names = [ "a" "b" ]; in { systemd.services = lib.genAttrs (names ++ lib.optionals x [ "c" ]) (_: { }); }`, "system a.service, system b.service, system c.service"},
		{"genAttrs unknown", `{ systemd.services = lib.genAttrs cfg.names (_: { }); }`, "system *.service"},
		{"genAttrs partly", `{ systemd.services = lib.genAttrs ([ "a" "b-${x}" ] ++ more) (_: { }); }`, "system *.service, system a.service, system b-*.service"},
		{"mapAttrs", `{ systemd.services = lib.mapAttrs (n: v: { }) { a = 1; b = 2; }; }`, "system a.service, system b.service"},
		{"mapAttrs'", "{ systemd.services = lib.mapAttrs' (n: v: lib.nameValuePair \"web-${n}\" { }) cfg.sites; }", "system web-*.service"},
		{"mapAttrs' set", "{ systemd.services = lib.mapAttrs' (n: v: { name = \"${n}-web\"; value = { }; }) cfg.sites; }", "system *-web.service"},
		{"listToAttrs", "{ systemd.services = builtins.listToAttrs (map (n: { name = \"web-${n}\"; value = { }; }) names); }", "system web-*.service"},
		{"listToAttrs list", `{ systemd.services = lib.listToAttrs [ (lib.nameValuePair "a" { }) ]; }`, "system a.service"},
		{"computed key", "{ systemd.services.\"a-${x}-b\" = { }; systemd.timers.${y} = { }; }", "system *.timer, system a-*-b.service"},
		{"local function", "let mk = n: { \"web-${n}\" = { }; }; in { systemd.services = mk 1; }", "system web-*.service"},
		{"unknown value", `{ systemd.services = import ./x.nix; }`, "system *.service"},
		{"unknown systemd", `{ config.systemd = import ./x.nix; }`, "system *.*"},
		{"not a module", `mkDerivation { systemd = systemdMinimal; }`, ""},
		{"inherit", `{ systemd.services = { inherit (units) a; inherit b; }; }`, "system a.service, system b.service"},
		{"declaration", `{ options.systemd.services = mkOption { }; options = { systemd = attrs; }; }`, ""},
		{"units", `{ systemd.units."a.service" = { }; systemd.units."b.mount".text = ""; }`, "system a.service, system b.mount"},
		{"startAt", `{ systemd.services.a = { startAt = "daily"; }; }`, "system a.service, system a.timer"},
		{"aliases", `{ systemd.services.a.aliases = [ "b.service" ]; }`, "system a.service, system b.service"},
		{"mounts", `{ systemd.mounts = [ { where = "/var/lib/my-app"; what = "x"; } ]; systemd.automounts = [ { where = "/a"; } ]; }`, "system a.automount, system var-lib-my\\x2dapp.mount"},
		{"computed mount", `{ systemd.mounts = [ { where = cfg.dir; } ]; }`, "system *.mount"},
		{"home manager", `{ systemd.user.services.a = { Unit.Description = "x"; Service.ExecStart = "y"; }; }`, "user a.service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := extract(t, tc.source)
			var got []string
			for _, d := range f.Defs {
				got = append(got, fmt.Sprintf("%s %s.%s", d.Manager, d.Name, d.Kind))
			}
			for _, o := range f.Open {
				kind := o.Kind
				if kind == "" {
					kind = "*"
				}
				got = append(got, fmt.Sprintf("%s %s*%s.%s", o.Manager, o.Prefix, o.Suffix, kind))
			}
			slices.Sort(got)
			if got := strings.Join(slices.Compact(got), ", "); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestDefinitionPlace(t *testing.T) {
	source := `{ config, ... }: {
  systemd.services.first = { description = "The first"; };
  systemd.services."se cond".description = "The second";
  systemd.services = lib.genAttrs [ "third" ] (_: { description = "Any"; });
  containers.c.config.systemd.services.fourth = { };
}`
	f := extract(t, source)
	want := []struct {
		at, description, place string
		certain                bool
	}{
		{"first", "The first", "", true}, {`"se cond"`, "The second", "", true}, {"third", "Any", "", true}, {"fourth", "", "containers.c", true},
	}
	if len(f.Defs) != len(want) {
		t.Fatalf("got %+v", f.Defs)
	}
	for i, w := range want {
		d := f.Defs[i]
		if textAt(source, d.Range) != w.at || d.Description != w.description || d.Certain != w.certain || d.Place != w.place {
			t.Errorf("got %+v at %s, want %+v", d, textAt(source, d.Range), w)
		}
	}
}

func TestReferences(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"lists", `{ systemd.services.a = { after = [ "b.service" "c.target" ]; wantedBy = [ "d.target" ]; }; }`,
			"system after b.service, system after c.target, system wantedBy d.target"},
		{"dotted", `{ systemd.timers.a.partOf = lib.mkForce [ "b.service" ]; }`, "system partOf b.service"},
		{"managers", `{ systemd.user.paths.a.after = [ "b.service" ]; boot.initrd.systemd.targets.a.before = [ "c.service" ]; }`,
			"user after b.service, initrd before c.service"},
		{"joined", `let more = [ "b.service" ]; in { systemd.services.a.after = lib.mkIf x (more ++ lib.optional y "c.service" ++ lib.optionals z [ "d.service" ]); }`,
			"system after b.service, system after c.service, system after d.service"},
		{"variable string", `let u = if x then "b.target" else "b.service"; in { systemd.services.a.after = [ u ]; }`, "system after b.target, system after b.service"},
		{"variable unit", `let u = { requires = [ "b.service" ]; }; in { systemd.services.a = u; systemd.services.c = u; }`, "system requires b.service"},
		{"function unit", `let mk = x: { requires = [ "b.service" ]; }; in { systemd.services.a = mk 1; }`, "system requires b.service"},
		{"genAttrs", `{ systemd.services = lib.genAttrs names (n: { requires = [ "b.service" ]; }) // { }; }`, "system requires b.service"},
		{"sections", `{ systemd.timers.a.timerConfig.Unit = "b.service"; systemd.paths.a.pathConfig = { Unit = "c.service"; }; systemd.sockets.a.socketConfig.Service = "d.service"; systemd.services.a = { serviceConfig.Slice = [ "e.slice" "" ]; unitConfig = { JoinsNamespaceOf = "f.service g.service"; Description = "x.service"; }; }; }`,
			"system Unit b.service, system Unit c.service, system Service d.service, system Slice e.slice, system Slice , system JoinsNamespaceOf f.service, system JoinsNamespaceOf g.service, system - x.service"},
		{"home manager", `{ systemd.user.services.a = { Unit.After = [ "b.service" ]; Install = { WantedBy = [ "c.target" ]; }; Timer.Unit = "d.service"; }; }`,
			"user After b.service, user WantedBy c.target, user Unit d.service"},
		{"elsewhere", `{ x = [ "b.service" "not a.service" "/etc/c.service" "d.conf" ".service" ]; "e.service" = 1; }`, "system - b.service"},
		{"computed", "{ systemd.services.a.after = [ \"${x}.service\" ]; }", ""},
		{"mounts", `{ systemd.mounts = [ { where = "/a"; after = [ "b.service" ]; } ]; }`, "system after b.service"},
		{"not a unit", `{ services.x.after = [ "b" ]; }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := extract(t, tc.source)
			var got []string
			for _, r := range f.Refs {
				option := r.Option
				if option == "" {
					option = "-"
				}
				got = append(got, fmt.Sprintf("%s %s %s", r.Manager, option, r.Text))
				if at := textAt(tc.source, r.Range); at != r.Text {
					t.Errorf("%s has the range of %s", r.Text, at)
				}
			}
			if got := strings.Join(got, ", "); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestSplit(t *testing.T) {
	for text, want := range map[string]string{
		"a.service": "a service", "a.b@c.timer": "a.b@c timer", `var-lib\x2dx.mount`: `var-lib\x2dx mount`,
		"a": "", ".service": "", "a.conf": "", "a b.service": "", "a/b.service": "", "a.service ": "",
	} {
		name, kind, ok := Split(text)
		if got := strings.TrimSpace(name + " " + kind); got != want || ok != (want != "") {
			t.Errorf("%q: got %q", text, got)
		}
	}
}

// Work must grow with the file, however often a value is used.
func TestStepsGrowLinearly(t *testing.T) {
	for name, source := range map[string]func(n int) string{
		"one value in many units": func(n int) string {
			return "let u = { after = [ " + strings.Repeat(`"a.service" `, n) + "]; }; in { " + strings.Repeat("systemd.services.a = u; ", n) + "}"
		},
		"variables that lead to each other": func(n int) string {
			var b strings.Builder
			b.WriteString("let v0 = [ ];\n")
			for i := range n {
				fmt.Fprintf(&b, "v%d = v%d ++ v%d;\n", i+1, i, i)
			}
			fmt.Fprintf(&b, "in { systemd.services.a.after = v%d; }", n)
			return b.String()
		},
		"nested sets": func(n int) string {
			return strings.Repeat("{ systemd = ", n) + "1" + strings.Repeat("; }", n)
		},
	} {
		count := func(n int) int {
			tree, err := syntax.Parse([]byte(source(n)))
			if err != nil {
				t.Fatal(err)
			}
			w := newWalker(tree, scopes.Analyze(tree))
			w.run()
			return w.steps
		}
		if small, large := count(200), count(400); large > small*5/2 {
			t.Errorf("%s: %d steps, and %d for twice the file", name, small, large)
		}
	}
}
