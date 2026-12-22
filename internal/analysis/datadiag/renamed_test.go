package datadiag

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// The latest release of each system in the table.
var latest = renamed.Releases{NixOS: 5, HomeManager: 5}

func TestRenamedOptions(t *testing.T) {
	index := loadOptionsIndex(t)
	home25 := renamed.Releases{NixOS: 3, HomeManager: 3}
	const (
		opengl = "option hardware.opengl.enable was renamed to hardware.graphics.enable"
		git    = "option programs.git.userName was renamed to programs.git.settings.user.name"
	)
	for _, tt := range []struct {
		name string
		at   renamed.Releases
		src  string
		want []string // flagged text: message => replacement
	}{
		{"plain", latest, `{ config, ... }: { hardware.opengl.enable = true; }`,
			[]string{"hardware.opengl.enable: " + opengl + " => hardware.graphics.enable"}},
		{"nested", latest, `{ config, ... }: { hardware = { opengl.enable = true; }; }`,
			[]string{"opengl.enable: " + opengl + " => graphics.enable"}},
		{"prefix not shared", latest, `{ config, ... }: { hardware.opengl = { enable = true; }; }`, []string{"enable: " + opengl}},
		{"under config", latest, `{ config, ... }: { config.hardware."opengl".enable = true; }`,
			[]string{`config.hardware."opengl".enable: ` + opengl + " => config.hardware.graphics.enable"}},
		{"through functions", latest, `{ config, lib, ... }: let x = 1; in { config = lib.mkIf x (lib.mkMerge [ { hardware.opengl.enable = true; } ]); }`,
			[]string{"hardware.opengl.enable: " + opengl + " => hardware.graphics.enable"}},
		{"merged with //", latest, `{ config, ... }: { hardware = { } // { opengl.enable = true; }; }`,
			[]string{"opengl.enable: " + opengl + " => graphics.enable"}},
		{"inherited", latest, `{ config, x, ... }: { hardware.opengl = { inherit (x) enable; }; }`, []string{"enable: " + opengl}},
		{"rec", latest, `{ config, ... }: rec { hardware.opengl.enable = true; }`, []string{"hardware.opengl.enable: " + opengl}},
		{"new one exists", latest, `{ config, ... }: { hardware.opengl.enable = true; hardware.graphics.enable = true; }`,
			[]string{"hardware.opengl.enable: " + opengl}},
		{"new one may exist", latest, `{ config, x, ... }: { hardware.opengl.enable = true; hardware.graphics = x; }`,
			[]string{"hardware.opengl.enable: " + opengl}},
		{"beside the new one", latest, `{ config, ... }: { hardware.opengl.enable = true; hardware.graphics.enable32Bit = true; }`,
			[]string{"hardware.opengl.enable: " + opengl + " => hardware.graphics.enable"}},
		{"inside a renamed option", latest, `{ config, ... }: { nix.sandboxPaths.x = 1; networking.firewall.enable = true; services.fail2ban.enable = true; system.stateVersion = "25.11"; }`,
			[]string{"nix.sandboxPaths.x: option nix.sandboxPaths was renamed to nix.settings.extra-sandbox-paths => nix.settings.extra-sandbox-paths.x"}},
		{"into settings", latest, `{ config, ... }: { services.logind.killUserProcesses = true; }`,
			[]string{"services.logind.killUserProcesses: option services.logind.killUserProcesses was renamed to services.logind.settings.Login.KillUserProcesses => services.logind.settings.Login.KillUserProcesses"}},

		{"home manager", home25, `{ config, ... }: { programs.git = { userName = "a"; }; }`,
			[]string{"userName: " + git + " => settings.user.name"}},
		{"home manager, before", renamed.Releases{NixOS: 2, HomeManager: 2}, `{ config, ... }: { programs.git.userName = "a"; }`, nil},
		{"home manager, removed", latest, `{ config, ... }: { programs.git.userName = "a"; }`,
			[]string{"programs.git.userName: option programs.git.userName was removed: Use `programs.git.settings.user.name` instead."}},
		{"home manager in NixOS", home25, `{ config, u, ... }: { home-manager.users.${u} = { pkgs, ... }: { programs.git.userName = "a"; }; }`,
			[]string{"programs.git.userName: " + git + " => programs.git.settings.user.name"}},
		{"home manager in NixOS, one path", home25, `{ config, ... }: { home-manager.users.me.programs.git.userName = "a"; }`,
			[]string{"home-manager.users.me.programs.git.userName: " + git + " => home-manager.users.me.programs.git.settings.user.name"}},
		{"home manager shared modules", home25, `{ config, ... }: { home-manager.sharedModules = [ { programs.git.userName = "a"; } ]; }`,
			[]string{"programs.git.userName: " + git + " => programs.git.settings.user.name"}},
		{"NixOS option in a home manager file", latest, `{ config, ... }: { home.username = "a"; hardware.opengl.enable = true; }`, nil},
		{"shared, no sign", latest, `{ config, ... }: { fonts.enableFontDir = true; }`, nil},
		{"shared, sign of NixOS", latest, `{ config, ... }: { fonts.enableFontDir = true; system.stateVersion = "25.11"; }`,
			[]string{"fonts.enableFontDir: option fonts.enableFontDir was renamed to fonts.fontDir.enable => fonts.fontDir.enable"}},

		{"unknown release", renamed.Releases{}, `{ config, ... }: { hardware.opengl.enable = true; }`, nil},
		{"not a module", latest, `{ hardware.opengl.enable = true; }`, nil},
		{"two known options", latest, `{ hardware.opengl.enable = true; networking.firewall.enable = true; }`,
			[]string{"hardware.opengl.enable: " + opengl + " => hardware.graphics.enable"}},
		{"declared here", latest, `{ config, ... }: { options.hardware.opengl.enable = 1; config.hardware.opengl.enable = true; }`, nil},
		{"module disabled", latest, `{ config, ... }: { disabledModules = [ "x.nix" ]; hardware.opengl.enable = true; }`, nil},
		{"option used, not set", latest, `{ config, ... }: { x = config.hardware.opengl.enable; }`, nil},
		{"syntax error", latest, `{ config, ... }: { hardware.opengl.enable = true; x = ; }`, nil},
		{"dynamic", latest, `{ config, x, ... }: { hardware.${x}.enable = true; }`, nil},
	} {
		tree := mustParse(t, tt.src)
		var got []string
		for _, d := range RenamedOptions(tree, index, tt.at) {
			line := tt.src[tree.OffsetAt(d.Range.Start):tree.OffsetAt(d.Range.End)] + ": " + d.Message
			for _, s := range d.Suggestions {
				line += " => " + s
			}
			got = append(got, line)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, strings.Join(got, "\n     "), strings.Join(tt.want, "\n     "))
		}
	}
}

func TestRenamedOptionEdits(t *testing.T) {
	src := `{ config, ... }: {
  hardware.opengl = { enable = true; };
  hardware.opengl.driSupport32Bit = true;
  nix.useChroot = true;
  nix.useSandbox = true;
  system.stateVersion = "25.11";
}`
	tree := mustParse(t, src)
	edits := RenamedOptionEdits(tree, loadOptionsIndex(t), latest)
	slices.Reverse(edits)
	got := src
	for _, e := range edits {
		got = got[:tree.OffsetAt(e.Range.Start)] + string(e.NewText) + got[tree.OffsetAt(e.Range.End):]
	}
	// The second sandbox option would define the same name twice.
	want := strings.NewReplacer("opengl.driSupport32Bit", "graphics.enable32Bit", "useChroot", "settings.sandbox").Replace(src)
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

// TestCorpusRenamedOptions prints what the check says about the repositories
// under $NIXLS_CORPUS/repos, using the lock file nearest above each file.
func TestCorpusRenamedOptions(t *testing.T) {
	t.Parallel()
	dir, index := corpusOptions(t)
	repos, err := os.ReadDir(filepath.Join(dir, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	var files, locked, found, fixable int
	var spent time.Duration
	for _, repo := range repos {
		if repo.Name() == "NixOS__nixpkgs" {
			continue
		}
		root := filepath.Join(dir, "repos", repo.Name())
		locks := map[string]renamed.Releases{}
		var releases func(dir string) renamed.Releases
		releases = func(dir string) renamed.Releases {
			if at, ok := locks[dir]; ok || len(dir) < len(root) {
				return at
			}
			if src, err := os.ReadFile(filepath.Join(dir, "flake.lock")); err == nil {
				lock, _ := flake.ParseLock(src)
				locks[dir] = renamed.ReleasesOf(lock)
			} else {
				locks[dir] = releases(filepath.Dir(dir))
			}
			return locks[dir]
		}
		eachNixFile(t, root, func(path string, src []byte) {
			files++
			at := releases(filepath.Dir(path))
			if at == (renamed.Releases{}) {
				return
			}
			tree, err := syntax.Parse(src)
			if err != nil {
				return
			}
			locked++
			start := time.Now()
			out := RenamedOptions(tree, index, at)
			spent += time.Since(start)
			for _, d := range out {
				found++
				fix := ""
				if len(d.Suggestions) > 0 {
					fixable++
					fix = " => " + d.Suggestions[0]
				}
				t.Logf("%s:%d %+v %s%s", strings.TrimPrefix(path, dir+"/repos/"), d.Range.Start.Line+1, at, d.Message, fix)
			}
		})
	}
	t.Logf("%d findings, %d with a fix, in %d files with a known release of %d, %v per file", found, fixable, locked, files, spent/time.Duration(max(locked, 1)))
}
