package server

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestLibOfTheFlakeInput covers the ways a flake.nix gets lib from its input.
func TestLibOfTheFlakeInput(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "flake.lock"), pinnedLock)
	handler := newTestHandler()
	defer handler.Close()
	nixpkgs := pinTestNixpkgs(t, handler)
	initWorkspace(t, handler, root)
	const system, mkIf = "flake.nix:11", "lib/modules.nix:4"
	for _, tc := range []struct{ outputs, place, hover string }{
		{"{ nixpkgs, ... }: let inherit (nixpkgs) lib; in lib.nixos|System { }", system, "lib.nixosSystem args"},
		{"{ nixpkgs, ... }: let inherit (nixpkgs) lib; in lib.mk|If", mkIf, "lib.mkIf"},
		{"{ nixpkgs, ... }: let inherit (nixpkgs) lib; in { inherit (lib) mk|If; }", mkIf, "lib.mkIf"},
		{"inputs: let inherit (inputs.nixpkgs) lib; in lib.mk|If", mkIf, "lib.mkIf"},
		{"{ nixpkgs, ... }: let lib = nixpkgs.lib; in lib.nixos|System { }", system, "lib.nixosSystem args"},
		{"{ nixpkgs, ... }: let lib = nixpkgs.lib; in lib.mk|If", mkIf, "lib.mkIf"},
		{"{ nixpkgs, ... }: nixpkgs.lib.nixos|System { }", system, "lib.nixosSystem args"},
		{"inputs: inputs.nixpkgs.lib.nixos|System { }", system, "lib.nixosSystem args"},
		{"inputs: inputs.nixpkgs.lib.mk|If", mkIf, "lib.mkIf"},
		{"{ other, ... }: let inherit (other) lib; in lib.mk|If", "", ""},
		{"{ nixpkgs, ... }: let inherit (nixpkgs) lib; in lib.no|ne", "", ""},
	} {
		source := "{ inputs.nixpkgs.url = \"github:NixOS/nixpkgs\"; outputs = " + tc.outputs + "; }"
		if got := jump(t, handler, root, nixpkgs, "flake.nix", source); got != tc.place {
			t.Errorf("%s: jump = %q, want %q", tc.outputs, got, tc.place)
		}
		got := hoverAt(t, handler, root, "flake.nix", source)
		if tc.hover == "" && strings.Contains(got, "lib.") || !strings.Contains(got, tc.hover) {
			t.Errorf("%s: hover = %q, want %q", tc.outputs, got, tc.hover)
		}
	}
}

func hoverAt(t *testing.T, handler *Handler, root, name, source string) string {
	t.Helper()
	uri, line, character := openAt(t, handler, root, name, source)
	if hover := requestHover(t, handler, uri, line, character); hover != nil {
		return hover.Contents.Value
	}
	return ""
}

func TestHoverOnNumberTypes(t *testing.T) {
	root := t.TempDir()
	handler := newTestHandler()
	defer handler.Close()
	initWorkspace(t, handler, root)
	for name, want := range map[string]string{
		"ints.between": "between", "ints.unsigned": "not negative", "ints.positive": "above zero", "ints.u16": "65535",
		"numbers.positive": "above zero", "strMatching": "strMatching", "nonEmptyStr": "string",
	} {
		source := "{ lib, ... }: { a = lib.types." + name + "|; }"
		if got := hoverAt(t, handler, root, "m.nix", source); !strings.Contains(got, "lib.types."+name) || !strings.Contains(got, want) {
			t.Errorf("types.%s: hover = %q", name, got)
		}
	}
}

func TestHelperJumps(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "flake.lock"), pinnedLock)
	handler := newTestHandler()
	defer handler.Close()
	nixpkgs := pinTestNixpkgs(t, handler)
	initWorkspace(t, handler, root)
	const builders = "pkgs/build-support/trivial-builders/default.nix"
	for source, want := range map[string]string{
		"{ pkgs, ... }: pkgs.write|Text \"a\" \"b\"":          builders + ":7",
		"{ pkgs, ... }: with pkgs; run|Command \"a\" { }":     builders + ":6",
		"{ pkgs, ... }: pkgs.call|Package ./x.nix { }":        "pkgs/top-level/splice.nix:3",
		"{ pkgs, ... }: pkgs.imageTools.build|Image { }":      "pkgs/build-support/imagetools/default.nix:4",
		"{ pkgs, ... }: { inherit (pkgs.imageTools) pu|ll; }": "pkgs/build-support/imagetools/default.nix:7",
	} {
		if got := jump(t, handler, root, nixpkgs, "m.nix", source); got != want {
			t.Errorf("%s: jump = %q, want %q", source, got, want)
		}
	}
}

// TestGroupHover covers an option path that ends at a group.
func TestGroupHover(t *testing.T) {
	root := t.TempDir()
	handler := newTestHandler()
	defer handler.Close()
	initWithOptions(t, handler, root, optionsFixturePath(t))
	for _, tc := range []struct{ source, want string }{
		{"{ networking.fire|wall.enable = true; }", "**networking.firewall**\n\nA group of 2 options: `allowedTCPPorts`, `enable`"},
		{"{ config, ... }: { time.timeZone = config.networking.fire|wall; }", "A group of 2 options"},
		{"{ services.open|ssh.enable = true; }", "A group of 2 options: `enable`, `settings`"},
		{"{ networking.no|thing.enable = true; }", ""},
		{"{ a = 1; net|working = 2; }", ""},
		{"{ config, ... }: { net|working.firewall.enable = true; }", "**networking**"},
	} {
		got := hoverAt(t, handler, root, "m.nix", tc.source)
		if tc.want == "" && strings.Contains(got, "A group") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: hover = %q, want %q", tc.source, got, tc.want)
		}
	}
}
