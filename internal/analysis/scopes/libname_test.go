package scopes

import (
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestLibraryNameAt asks about the name at the mark.
func TestLibraryNameAt(t *testing.T) {
	tests := []struct{ src, want string }{
		{"{ lib }: lib.strings.jo¦in", "lib strings.join"},
		{"{ lib }: lib.str¦ings.join", "lib strings"},
		{"{ lib }: l¦ib.strings.join", ""},
		{"{ lib }: lib.mkIf¦ true", "lib mkIf"},
		{"{ lib }: with lib; mk¦If true", "lib mkIf"},
		{"{ lib }: let inherit (lib) mkIf; in mk¦If true", "lib mkIf"},
		{"{ lib }: let inherit (lib.strings) jo¦in; in 1", "lib strings.join"},
		{"{ lib }: let inherit (lib) mkIf; in { inherit mk¦If; }", "lib mkIf"},
		{"{ nixpkgs }: let inherit (nixpkgs) lib; in lib.mk¦If", "lib mkIf"},
		{"{ nixpkgs }: let inherit (nixpkgs) lib; in { inherit (lib.strings) jo¦in; }", "lib strings.join"},
		{"{ nixpkgs }: let inherit (nixpkgs) lib; inherit (lib) mkIf; in mk¦If true", "lib mkIf"},
		{"{ lib }: { mk¦If = lib.mkIf; }", ""},
		{"{ lib }: lib.${x}.jo¦in", ""},
		{"{ lib }: lib.jo¦in or 1", "lib join"},
		{"{ pkgs }: pkgs.lib.mk¦If", "lib mkIf"},
		{"{ pkgs }: pkgs.stdenv.mkDeriv¦ation { }", "pkgs stdenv.mkDerivation"},
		{"{ pkgs }: pkgs.std¦env.mkDerivation { }", "pkgs stdenv"},
		{"{ pkgs }: with pkgs; mkSh¦ell { }", "pkgs mkShell"},
		{"{ stdenv }: stdenv.mkDeriv¦ation { }", "pkgs stdenv.mkDerivation"},
		{"{ mkShell }: mkSh¦ell { }", "pkgs mkShell"},
		{"{ pkgs }: let inherit (pkgs) mkSh¦ell; in 1", "pkgs mkShell"},
		{"let mkShell = 1; in mkSh¦ell", ""},
		{"let lib = { }; in lib.jo¦in", ""},
		{"{ lib }: \"${lib.jo¦in}\"", "lib join"},
		{"{ lib }: # jo¦in\n1", ""},
		{"{ lib }: lib.\"jo¦in\"", "lib join"},
		{"{ lib }: lib.\"¦join\"", "lib join"},
		{"{ lib }: { inherit (lib) \"jo¦in\"; }", "lib join"},
		{"{ lib }: lib.\"jo¦in${x}\"", ""},
	}
	for _, tc := range tests {
		before, after, _ := strings.Cut(tc.src, "¦")
		tree, err := syntax.Parse([]byte(before + after))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if name, ok := Analyze(tree).LibraryNameAt(tree, tree.PositionAt(len(before))); ok {
			got = "pkgs "
			if name.Lib {
				got = "lib "
			}
			got += strings.Join(name.Path, ".")
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
		}
	}
}
