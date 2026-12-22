package scopes

import (
	"strings"
	"testing"
)

func TestLibPath(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"formal", "{ lib, ... }: lib.strings.concatLines", "strings.concatLines"},
		{"parameter", "lib: lib.mkIf", "mkIf"},
		{"under with pkgs", "{ pkgs }: with pkgs; lib.mkIf", "mkIf"},
		{"lib itself", "{ lib }: lib", ""},
		{"of pkgs", "{ pkgs }: pkgs.lib.mkIf", "mkIf"},
		{"alias", "{ pkgs }: let l = pkgs.lib; in l.mkIf", "mkIf"},
		{"inherited", "{ lib }: let inherit (lib) mkIf; in mkIf", "mkIf"},
		{"inherited deeper", "{ lib }: let inherit (lib.strings) join; in join", "strings.join"},
		{"with", "{ lib }: with lib; mkIf", "mkIf"},
		{"with deeper", "{ lib }: with lib.types; str", "types.str"},
		{"with twice", "{ lib }: with lib; with lib.types; str", "types.str"},
		{"import of a search path", "(import <nixpkgs> { }).lib.mkIf", "mkIf"},
		{"import of lib", "let lib = import <nixpkgs/lib>; in lib.mkIf", "mkIf"},
		{"flake input", "{ nixpkgs, ... }: nixpkgs.lib.mkIf", "mkIf"},
		{"flake inputs", "{ inputs, ... }: inputs.nixpkgs.lib.mkIf", "mkIf"},
		{"default is lib", "{ pkgs, lib ? pkgs.lib }: lib.mkIf", "mkIf"},

		{"inherited from an input", "{ nixpkgs, ... }: let inherit (nixpkgs) lib; in lib.mkIf", "mkIf"},
		{"inherited from the inputs", "inputs: let inherit (inputs.nixpkgs) lib; in lib.mkIf", "mkIf"},
		{"inherited input", "inputs: let inherit (inputs) nixpkgs; in nixpkgs.lib.mkIf", "mkIf"},
		{"chain", "inputs: let inherit (inputs.nixpkgs) lib; inherit (lib) types; in types.str", "types.str"},
		{"long chain", "inputs: let inherit (inputs) nixpkgs; inherit (nixpkgs) lib; inherit (lib) types; inherit (types) str; in str", "types.str"},
		{"with after inherit", "{ nixpkgs }: let inherit (nixpkgs) lib; in with lib; mkIf", "mkIf"},
		{"inherited from another input", "{ other }: let inherit (other) lib; in lib.mkIf", "no"},
		{"inherited from an own folder", "let nixpkgs = ./x; inherit (nixpkgs) lib; in lib.mkIf", "no"},
		{"circle", "let inherit (a) b; inherit (b) a; in a.lib", "no"},
		{"circle of lib", "let inherit (lib) lib; in lib.mkIf", "no"},

		{"undefined", "lib.mkIf", "no"},
		{"under an unknown with", "{ x }: with x; lib.mkIf", "no"},
		{"own set", "let lib = { mkIf = 1; }; in lib.mkIf", "no"},
		{"own file", "let lib = import ./lib.nix; in lib.mkIf", "no"},
		{"extended", "{ lib }: let l = lib // { mkIf = 1; }; in l.mkIf", "no"},
		{"extend", "{ lib }: (lib.extend f).mkIf", "no"},
		{"default is another file", "{ lib ? import ./lib.nix }: lib.mkIf", "no"},
		{"default is unknown", "{ lib ? f 1 }: lib.mkIf", "no"},
		{"shadowed with", "{ lib, x }: with lib; with x; mkIf", "no"},
		{"with of pkgs inside", "{ lib, pkgs }: with lib; with pkgs; mkIf", "no"},
		{"local wins over with", "{ lib }: with lib; let mkIf = 1; in mkIf", "no"},
		{"another input", "{ inputs, ... }: inputs.flake-utils.lib.mkIf", "no"},
		{"local nixpkgs", "let nixpkgs = { }; in nixpkgs.lib.mkIf", "no"},
		{"fallback", "{ lib }: lib.mkIf or 1", "no"},
		{"computed", "{ lib }: lib.${x}", "no"},
		{"applied", "{ lib }: lib.mkIf true", "no"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := analyze(t, tc.src)
			got := "no"
			if path, ok := f.LibPath(innermost(f)); ok {
				got = strings.Join(path, ".")
			}
			if got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

// A half-typed path has no node of its own, only its first name.
func TestLibPathMore(t *testing.T) {
	for _, tc := range []struct {
		src  string
		more []string
		want string
	}{
		{"{ lib }: lib", []string{"strings"}, "strings"},
		{"{ pkgs }: pkgs", []string{"lib", "strings"}, "strings"},
		{"{ pkgs }: pkgs", nil, "no"},
		{"{ pkgs }: pkgs", []string{"hello"}, "no"},
		{"{ inputs }: inputs", []string{"nixpkgs", "lib"}, ""},
		{"{ nixpkgs }: nixpkgs", []string{"lib", "types"}, "types"},
		{"{ nixpkgs }: nixpkgs", []string{"types"}, "no"},
	} {
		f := analyze(t, tc.src)
		got := "no"
		if path, ok := f.LibPath(innermost(f), tc.more...); ok {
			got = strings.Join(path, ".")
		}
		if got != tc.want {
			t.Errorf("%s with %v: got %q, want %q", tc.src, tc.more, got, tc.want)
		}
	}
}

func TestPackagePath(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"{ pkgs }: pkgs.mkShell", "mkShell"},
		{"{ mkShell }: mkShell", "mkShell"},
		{"{ stdenv }: stdenv.mkDerivation", "stdenv.mkDerivation"},
		{"{ pkgs }: with pkgs; mkShell", "mkShell"},
		{"{ pkgs }: with pkgs; stdenv.mkDerivation", "stdenv.mkDerivation"},
		{"{ pkgs }: let inherit (pkgs) stdenv; in stdenv.mkDerivation", "stdenv.mkDerivation"},
		{"mkShell", "no"},
		{"let mkShell = x: x; in mkShell", "no"},
		{"{ mkShell ? x: x }: mkShell", "no"},
		{"mkShell: mkShell", "no"},
		{"{ x, pkgs }: with pkgs; with x; mkShell", "no"},
	} {
		f := analyze(t, tc.src)
		got := "no"
		if path, ok := f.PackagePath(innermost(f)); ok {
			got = strings.Join(path, ".")
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestTopOrigin(t *testing.T) {
	for _, tc := range []struct {
		src  string
		path []string
		args int
		want string
	}{
		{"{ a }: b: a", nil, 0, "{ a }: b: a"},
		{"{ a }: b: a", nil, 1, "b: a"},
		{"{ f = x: x; }", []string{"f"}, 0, "x: x"},
		{"{ lib }: { f = x: x; }", []string{"f"}, 1, "x: x"},
		{"{ lib }: { f = x: x; }", []string{"f"}, 0, ""},
		{"{ f = 1; }", []string{"f"}, 0, ""},
	} {
		o := analyze(t, tc.src).TopOrigin(tc.path, tc.args)
		got := ""
		if o.Kind == OriginValue && !o.Expr.IsZero() {
			got = o.Expr.Text()
		}
		if got != tc.want {
			t.Errorf("%s at %v after %d: got %q, want %q", tc.src, tc.path, tc.args, got, tc.want)
		}
	}
}
