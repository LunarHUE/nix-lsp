package server

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
)

const flockModule = `{ config, lib, ... }: {
  options.flock = {
    offline = lib.mkEnableOption "offline mode";
    update = {
      channel = lib.mkOption { type = lib.types.str; default = "stable"; };
      pullRequest = lib.mkOption { type = lib.types.nullOr lib.types.int; default = null; };
      settings = lib.mkOption { type = lib.types.submodule { options.interval = lib.mkOption { }; }; };
      nodes = lib.mkOption { type = lib.types.attrsOf (lib.types.submodule { options.address = lib.mkOption { }; }); };
      extra = lib.mkOption { type = lib.types.anything; };
      raw = lib.mkOption { };
    };
  };
}
`

// quiet waits until neither the diagnostics nor the options of the workspace change.
func (o *ownTester) quiet() {
	o.Helper()
	for range 4 { // a finding needs the options, then a search for its name
		settle(o.T, o.handler)
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		own := &o.handler.own
		own.mu.Lock()
		idle := own.idle
		own.mu.Unlock()
		if idle != nil {
			select {
			case <-idle:
			case <-ctx.Done():
				o.Fatal(ctx.Err())
			}
		}
		cancel()
	}
	settle(o.T, o.handler)
}

// reads returns the messages of the check in a file.
func (o *ownTester) reads(name string) (found []string) {
	o.Helper()
	o.quiet()
	shown, _ := o.handler.notifier.(*recorder).at(o.uri(name))
	for _, d := range shown {
		if d.Code == datadiag.CodeUnknownOptionRead {
			found = append(found, d.Message)
		}
	}
	return found
}

func unknownRead(path, name string) string {
	return path + " is not a declared option, so this always uses the fallback; did you mean " + name + "?"
}

func TestOptionReads(t *testing.T) {
	channel := []string{unknownRead("flock.update.chanel", "channel")}
	for _, tc := range []struct {
		name string
		src  string
		more map[string]string
		want []string
	}{
		{"read of config", `{ config, ... }: { a = config.flock.update.chanel or "stable"; }`, nil, channel},
		{"through a local name", `{ config, ... }: let cfg = config.flock.update; in { a = cfg.chanel or "stable"; }`, nil, channel},
		{"two local names", `{ config, ... }: let f = config.flock; u = f.update; in { a = u.chanel or "stable"; }`, nil, channel},
		{"a local name with the same spelling", `{ config, ... }: let chanel = config.flock.update.chanel or null; in { a = chanel; }`, nil, channel},
		{"quoted", `{ config, ... }: { a = config.flock.update."chanel" or "stable"; }`, nil, channel},
		{"a group", `{ config, ... }: { a = config.flock.updte.channel or "stable"; }`, nil, []string{unknownRead("flock.updte", "update")}},
		{"the rest is dynamic", `{ config, x, ... }: { a = config.flock.updte.${x} or "stable"; }`, nil, []string{unknownRead("flock.updte", "update")}},
		{"twice in the workspace", `{ config, ... }: { a = config.flock.update.chanel or "stable"; }`,
			map[string]string{"b.nix": `{ config, ... }: { b = config.flock.update.chanel or null; }`}, channel},
		{"a comment has the name", `{ config, ... }: { a = config.flock.update.chanel or "stable"; } # chanel`, nil, channel},
		{"declared in another file by a helper", `{ config, ... }: { a = config.flock.log.levle or 1; }`,
			map[string]string{"log.nix": `{ lib, ... }: let opt = d: lib.mkOption { default = d; }; in { options.flock.log.level = opt 1; }`},
			[]string{unknownRead("flock.log.levle", "level")}},
		{"another file has options that nobody can read", `{ config, ... }: { a = config.flock.update.chanel or "stable"; }`,
			map[string]string{"extract.nix": `{ walk, tree }: { options = walk tree; } # each mkOption`}, channel},
		{"a module with the group has options that nobody can read", `{ config, ... }: { a = config.flock.update.chanel or "stable"; }`,
			map[string]string{"b.nix": `{ lib, x, ... }: { options = { flock.update.mode = lib.mkOption { }; ${x}.a = lib.mkOption { }; }; }`}, nil},
		{"in a namespace of nixpkgs", `{ config, ... }: { a = config.networking.mesh.adress or 1; }`,
			map[string]string{"mesh.nix": `{ lib, ... }: { options.networking.mesh.address = lib.mkOption { }; }`},
			[]string{unknownRead("networking.mesh.adress", "address")}},

		{"correct name", `{ config, ... }: { a = config.flock.update.channel or "stable"; b = config.flock.update or { }; }`, nil, nil},
		{"no option is near", `{ config, ... }: { a = config.flock.telemetry.enable or false; b = config.flock.update.proxy or null; }`, nil, nil},
		{"namespace of nobody", `{ config, ... }: { a = config.flok.update.channel or null; b = config.other.chanel or null; }`, nil, nil},
		{"namespace of nixpkgs only", `{ config, ... }: { a = config.networking.firewal.enable or false; }`, nil, nil},
		{"no fallback", `{ config, ... }: { a = config.flock.update.chanel; }`, nil, nil},
		{"test", `{ config, ... }: { a = config.flock.update ? chanel; }`, nil, nil},
		{"two near names", `{ config, ... }: { a = config.flock.net.porta or 1; }`,
			map[string]string{"net.nix": `{ lib, ... }: { options.flock.net = { ports = lib.mkOption { }; portb = lib.mkOption { }; }; }`}, nil},
		{"two near names in two files", `{ config, ... }: { a = config.flock.net.porta or 1; }`,
			map[string]string{
				"net.nix": `{ lib, ... }: { options.flock.net.ports = lib.mkOption { }; }`,
				"b.nix":   `{ lib, ... }: { options.flock.net.portb = lib.mkOption { }; }`,
			}, nil},
		{"in a submodule", `{ config, ... }: { a = config.flock.update.settings.intervl or 1; }`, nil, nil},
		{"in attrsOf", `{ config, ... }: { a = config.flock.update.nodes.x.adress or 1; }`, nil, nil},
		{"in anything", `{ config, ... }: { a = config.flock.update.extra.chanel or 1; }`, nil, nil},
		{"in an option without a type", `{ config, ... }: { a = config.flock.update.raw.chanel or 1; }`, nil, nil},
		{"dynamic segment", `{ config, x, ... }: { a = config.flock.${x}.chanel or 1; b = config.flock.update."a${x}" or 1; }`, nil, nil},
		{"config is something else", `{ ... }: let config = { flock.update = { }; }; in { a = config.flock.update.chanel or 1; }`, nil, nil},
		{"another base", `{ options, ... }: { a = options.flock.update.chanel or 1; }`, nil, nil},
		{"config of a submodule", `{ lib, ... }: { options.my.x = lib.mkOption { type = lib.types.submodule ({ config, ... }: {
			options.y = lib.mkOption { default = config.flock.update.chanel or 1; }; }); }; }`, nil, nil},
		{"set elsewhere", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ flock.update = { chanel = "x"; }; }`}, nil},
		{"set by inherit", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ chanel, ... }: { flock.update = { inherit chanel; }; }`}, nil},
		{"read without a fallback elsewhere", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ config, ... }: { a = config.flock.update.chanel; }`}, nil},
		{"tested elsewhere", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ config, ... }: { a = config.flock.update ? chanel; }`}, nil},
		{"in a path of strings", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ lib, ... }: { imports = [ (lib.mkRenamedOptionModule [ "flock" "update" "chanel" ] [ "flock" "x" ]) ]; }`}, nil},
		{"in a file with a syntax error", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ flock.update.chanel = ; `}, nil},
		{"declared where nobody can follow", `{ config, ... }: { a = config.flock.update.chanel or 1; }`,
			map[string]string{"b.nix": `{ lib, unknown, ... }: unknown { options.flock.update.chanel = lib.mkOption { }; }`}, nil},
		{"the fallback reads the near name", `{ config, ... }: { a = config.flock.update.chanel or config.flock.update.channel; }`, nil, nil},
		{"the read around it has the near name", `{ config, ... }: { a = config.flock.update.channel or config.flock.update.chanel or 1; }`, nil, nil},
		{"names of any kind", `{ config, ... }: { a = config.users.users.x.homee or 1; b = config.users.users.homee.x or 1; }`,
			map[string]string{"b.nix": `{ lib, ... }: { options.users.home = lib.mkOption { }; }`}, nil},
		{"short name", `{ config, ... }: { a = config.flock.hw.gpu or 1; }`,
			map[string]string{"b.nix": `{ lib, ... }: { options.flock.hw.cpu = lib.mkOption { }; }`}, nil},
		{"another number", `{ config, ... }: { a = config.flock.net.ipv6 or 1; }`,
			map[string]string{"b.nix": `{ lib, ... }: { options.flock.net.ipv4 = lib.mkOption { }; }`}, nil},
		{"options from an import that is not there", `{ config, ... }: { a = config.flock.net.adress or 1; }`,
			map[string]string{
				"a.nix": `{ lib, ... }: { options.flock.net.address = lib.mkOption { }; }`,
				"b.nix": `{ lib, ... }: { options.flock.net = import ./missing.nix { inherit lib; }; config.x = lib.mkOption; }`,
			}, nil},
		{"the module imports a file that is not there", `{ config, ... }: { a = config.flock.net.adress or 1; }`,
			map[string]string{"b.nix": `{ lib, ... }: { imports = [ ./missing.nix ]; options.flock.net.address = lib.mkOption { }; }`}, nil},
		{"the module imports a module of another flake", `{ config, ... }: { a = config.flock.net.adress or 1; }`,
			map[string]string{"b.nix": `{ lib, inputs, ... }: { imports = [ inputs.x.nixosModules.y ]; options.flock.net.address = lib.mkOption { }; }`}, nil},
		{"options from a function nobody knows", `{ config, ... }: { a = config.flock.net.adress or 1; }`,
			map[string]string{"b.nix": `{ lib, inputs, ... }: { options.flock.net = { address = lib.mkOption { }; } // inputs.x.lib.more; }`}, nil},
		{"dynamic option name", `{ config, ... }: { a = config.flock.net.adress or 1; }`,
			map[string]string{"b.nix": `{ lib, x, ... }: { options.flock.net = { address = lib.mkOption { }; ${x} = lib.mkOption { }; }; }`}, nil},
		{"ignored", "{ config, ... }: {\n  a = config.flock.update.chanel or 1; # nixls: ignore unknown-option-read\n}", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"modules/flock.nix": flockModule, "reads.nix": tc.src}
			for name, text := range tc.more {
				files[name] = text
			}
			o := newOwnTester(t, files)
			if got := o.reads("reads.nix"); !slices.Equal(got, tc.want) {
				t.Errorf("a closed file has %q, want %q", got, tc.want)
			}
			openDocument(t, o.handler, o.uri("reads.nix"), tc.src)
			if got := o.reads("reads.nix"); !slices.Equal(got, tc.want) {
				t.Errorf("an open file has %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOptionReadFix(t *testing.T) {
	const src = "{ config, ... }: { a = config.flock.update.chanel or \"stable\"; }"
	o := newOwnTester(t, map[string]string{"flock.nix": flockModule, "reads.nix": src})
	uri := o.uri("reads.nix")
	openDocument(t, o.handler, uri, src)
	o.quiet()
	d := waitForDiagnosticCode(t, o.handler, uri, datadiag.CodeUnknownOptionRead)
	start := strings.Index(src, "chanel")
	if d.Severity != 2 || d.Range.Start.Character != start || d.Range.End.Character != start+len("chanel") {
		t.Errorf("diagnostic = %+v, want a warning on chanel", d)
	}
	action := actionByTitle(t, actionsFor(t, o.handler, uri, d), "Change to 'channel'")
	if got, want := applyEdits(t, src, action.Edit.Changes[uri]), strings.Replace(src, "chanel", "channel", 1); got != want {
		t.Errorf("the fix gives %s, want %s", got, want)
	}
}

// The findings of a file follow the other files, open or not.
func TestOptionReadsFollowOtherFiles(t *testing.T) {
	const src = `{ config, ... }: { a = config.flock.update.chanel or 1; }`
	for _, open := range []bool{false, true} {
		o := newOwnTester(t, map[string]string{"flock.nix": flockModule, "reads.nix": src, "more.nix": "{ }"})
		if open {
			openDocument(t, o.handler, o.uri("reads.nix"), src)
		}
		expect := func(when string, want bool) {
			t.Helper()
			if got := o.reads("reads.nix"); (len(got) > 0) != want {
				t.Errorf("open %v, %s: got %q", open, when, got)
			}
		}
		write := func(name, text string, kind int) {
			writeFile(t, filepath.Join(o.root, name), text)
			o.changed(name, kind)
		}
		expect("at first", true)
		write("more.nix", `{ flock.update.chanel = 1; }`, 2)
		expect("set in another file", false)
		write("more.nix", `{ }`, 2)
		expect("not set any more", true)
		write("flock.nix", strings.Replace(flockModule, "channel", "chanel", 1), 2)
		expect("declared with this name", false)
		write("flock.nix", flockModule, 2)
		expect("declared as before", true)
		write("more.nix", `{ lib, ... }: { options.flock.update = import ./late.nix lib; config.x = lib.mkOption; }`, 2)
		expect("other options are missing", false)
		write("late.nix", `lib: { late = lib.mkOption { }; }`, 1)
		expect("the missing file is there", true)
		openDocument(t, o.handler, o.uri("more.nix"), `{ flock.update.chanel = 1; }`)
		expect("set in the editor only", false)
	}
}

// A file without a warning must not keep it off after the options changed between two
// runs, and a warning must not stay.
func TestOptionReadsAcrossStarts(t *testing.T) {
	const src = `{ config, ... }: { a = config.flock.update.chanel or 1; }`
	root, dir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "reads.nix"), src)
	for i, module := range []string{
		strings.Replace(flockModule, "channel", "chanel", 1), flockModule, flockModule, "{ }", flockModule,
	} {
		writeFile(t, filepath.Join(root, "flock.nix"), module)
		h := newTestHandler()
		h.files.dir = dir
		initWithDatasets(t, h, root, optionsFixturePath(t), packagesFixturePath(t))
		o := &ownTester{t, &slotTester{handler: h, root: root}}
		got := o.reads("reads.nix")
		eventually(t, "the end of the pass", func() bool {
			h.files.mu.Lock()
			defer h.files.mu.Unlock()
			return h.files.path != "" && !h.files.open
		})
		h.Close()
		if want := module == flockModule; (len(got) > 0) != want {
			t.Errorf("start %d: got %q, want a warning: %v", i, got, want)
		}
	}
}

// Without a read that matters nobody looks for the options of the workspace.
func TestOptionReadsAreLazy(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flock.nix"), flockModule)
	writeFile(t, filepath.Join(root, "a.nix"), `{ config, x, ... }: { a = x.b.c or 1; b = config.flock.update.channel; c = config.x or 1; }`)
	h := newTestHandler()
	defer h.Close()
	initWithDatasets(t, h, root, optionsFixturePath(t), packagesFixturePath(t))
	settle(t, h)
	h.own.mu.Lock()
	defer h.own.mu.Unlock()
	if h.own.asked {
		t.Error("the server looked for options")
	}
}
