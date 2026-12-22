package datadiag

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
)

const rulesIndex = `{
  "networking.networkmanager.package": {"loc": ["networking","networkmanager","package"], "type": "package"},
  "networking.networkmanager.plugins": {"loc": ["networking","networkmanager","plugins"], "type": "list of package"},
  "networking.firewall.enable": {"loc": ["networking","firewall","enable"], "type": "boolean"},
  "environment.shells": {"loc": ["environment","shells"], "type": "list of (package or string)"},
  "programs.nh.enable": {"loc": ["programs","nh","enable"], "type": "boolean"},
  "programs.nh.clean.extraArgs": {"loc": ["programs","nh","clean","extraArgs"], "type": "string"},
  "programs.steam.enable": {"loc": ["programs","steam","enable"], "type": "boolean"},
  "services.tinc.networks": {"loc": ["services","tinc","networks"], "type": "attribute set of (submodule)"},
  "services.nginx.enable": {"loc": ["services","nginx","enable"], "type": "boolean"},
  "services.nginx.appendConfig": {"loc": ["services","nginx","appendConfig"], "type": "strings concatenated with \"\\n\""},
  "services.libvirtd.enable": {"loc": ["services","libvirtd","enable"], "type": "boolean"},
  "boot.extraModprobeConfig": {"loc": ["boot","extraModprobeConfig"], "type": "strings concatenated with \"\\n\""},
  "nix.settings": {"loc": ["nix","settings"], "type": "open submodule of attribute set of (string)"},
  "nix.settings.max-jobs": {"loc": ["nix","settings","max-jobs"], "type": "signed integer or value \"auto\" (singular enum)"},
  "nix.settings.experimental-features": {"loc": ["nix","settings","experimental-features"], "type": "list of string"},
  "system.stateVersion": {"loc": ["system","stateVersion"], "type": "string"}
}`

// flagged returns what both option checks report for a module with this body, as
// the flagged text of each diagnostic.
func flagged(t *testing.T, index *options.Index, body string) string {
	t.Helper()
	src := "{ config, lib, x, ... }: {\n" + body + "\n}\n"
	tree := mustParse(t, src)
	var out []string
	for _, d := range append(OptionDiagnostics(tree, index), OptionTypeDiagnostics(tree, index)...) {
		out = append(out, textInRange(t, src, d.Range))
	}
	return strings.Join(out, " ")
}

func TestOptionNameRules(t *testing.T) {
	index := mustIndex(t, rulesIndex)
	for _, tc := range []struct{ name, body, want string }{
		{"one letter", `services.ngnx.enable = true;`, "ngnx"},
		{"two letters swapped", `services.nignx.enable = true;`, "nignx"},
		{"two mistakes", `services.nixn.enable = true;`, ""},
		{"renamed in nixpkgs", `networking.networkmanager.packages = [ x ];`, ""},
		{"in Home Manager only", `programs.gh.enable = true;`, ""},
		{"value the correction rejects", `environment.shell = "bash";`, ""},
		{"value the correction accepts", `environment.shels = [ "bash" ];`, "shels"},
		{"child the correction lacks", `services.libvirt.enable = true; services.libvirt.connections = [ ];`, ""},
		{"child the correction lacks, nested", `services.libvirt = { enable = true; connections = [ ]; };`, ""},
		{"typo in the child too", `services.libvrtd.enabel = true;`, "libvrtd"},
		{"short third-party name", `services.tincr.networks.a = { };`, ""},
		{"declared in this file", `options.services.nginy.enable = x; config.services.nginy.enable = true;`, ""},
		{"declared after //", `options = { services = { a = x; } // { nginy = x; }; }; config.services.nginy.enable = true;`, ""},
		{"another option declared here", `options.services.other.enable = x; config.services.nginy.enable = true;`, "nginy"},
		{"tested first", `config = if config.services ? nginy then { services.nginy.enable = true; } else { };`, ""},
	} {
		if got := flagged(t, index, tc.body); got != tc.want {
			t.Errorf("%s: flagged %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOptionTypeRules(t *testing.T) {
	index := mustIndex(t, rulesIndex)
	for _, tc := range []struct{ name, body, want string }{
		{"other member of a union", `services.nginx.enable = true; nix.settings.max-jobs = "auto";`, ""},
		{"no member of a union", `services.nginx.enable = true; nix.settings.max-jobs = "many"; boot.extraModprobeConfig = "";`, `"many"`},
		{"list as a string", `boot.extraModprobeConfig = ""; nix.settings.experimental-features = "nix-command flakes";`, `"nix-command flakes"`},
		{"nix-darwin state version", `system.stateVersion = 6; nix.settings.max-jobs = "auto";`, ""},
		{"NixOS state version", `system.stateVersion = 25; boot.extraModprobeConfig = "";`, "25"},
		{"Home Manager type", `programs.nh = { enable = true; clean.extraArgs = [ "--keep" ]; };`, ""},
		{"NixOS type", `system.stateVersion = "25.11"; programs.nh = { enable = true; clean.extraArgs = [ "--keep" ]; };`, `[ "--keep" ]`},
		{"boolean everywhere", `programs.nh.enable = "yes";`, `"yes"`},
		{"interpolated string", `services.nginx.enable = "${x}";`, `"${x}"`},
		{"computed", `services.nginx.enable = lib.mkForce "yes";`, ""},
	} {
		if got := flagged(t, index, tc.body); got != tc.want {
			t.Errorf("%s: flagged %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPackageNameRules(t *testing.T) {
	data := loadPackages(t)
	for _, tc := range []struct{ name, src, want string }{
		{"typo", `{ pkgs }: pkgs.htoop`, "htoop"},
		{"another version", `{ pkgs }: pkgs.htop2`, ""},
		{"two mistakes", `{ pkgs }: pkgs.htooop`, ""},
		{"fallback", `{ pkgs }: pkgs.htoop or null`, ""},
		{"tested first", `{ pkgs }: if pkgs ? htoop then pkgs.htoop else null`, ""},
		{"defined here", `{ pkgs }: { packages.htoop = pkgs.htoop; }`, ""},
		{"another one defined here", `{ pkgs }: { packages.other = pkgs.htoop; }`, "htoop"},
	} {
		var out []string
		for _, d := range PackageDiagnostics(mustParse(t, tc.src), data) {
			out = append(out, textInRange(t, tc.src, d.Range))
		}
		if got := strings.Join(out, " "); got != tc.want {
			t.Errorf("%s: flagged %q, want %q", tc.name, got, tc.want)
		}
	}
}
