package main

import (
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/systemd"
)

// licenses returns the licenses of the documentation inside the binary.
func licenses() string {
	return `nixls contains documentation from these projects, under their licenses.
The files it comes from, and the programs that make them, are in
https://github.com/LunarHUE/nix-lsp under internal/analysis.

== systemd

The descriptions of unit settings are from the manual pages of systemd,
https://github.com/systemd/systemd, under LGPL-2.1-or-later. nixls shortens them.
The text of the license is at the end.

== Nix and Lix

The descriptions of builtins and settings are from the Nix and Lix manuals,
https://github.com/NixOS/nix and https://git.lix.systems/lix-project/lix, under
LGPL-2.1. The text of the license is at the end.

== nixpkgs

The descriptions of library functions and builders are from
https://github.com/NixOS/nixpkgs, under this license:

` + libdoc.License + `
== The license of systemd, Nix and Lix

` + systemd.License
}
