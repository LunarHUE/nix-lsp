package packages

import (
	"sort"
	"strings"
)

// wellknown.go holds a small curated table of stable nixpkgs attributes that are
// not derivations — aliases, function libraries, builders, and fetchers — and so
// never appear in the channel packages.json artifact. The server consults it only
// after a dataset Lookup misses, so a real package entry always wins. Entries
// carry Attr and Description only: with Pname and Version empty, Markdown()
// renders the Attr as the header and omits the version backticks.

// wellknownDescriptions maps each curated attribute to its one-line description.
// Attributes in the same family (fetchers, trivial writers) share a description
// string; each attr is still its own key so lookup stays a plain map access.
var wellknownDescriptions = map[string]string{
	"runtimeShell": "Path to the default build-time shell (non-interactive bash): " +
		"the string \"${bash}/bin/bash\", not a derivation.",
	"lib":         "The nixpkgs function library (attribute sets, lists, strings, licenses, ...).",
	"callPackage": "Calls a package function, auto-wiring its arguments from the package set.",
	"mkShell":     "Builds a development-shell derivation for `nix develop` / `nix-shell`.",

	"fetchurl":        fetcherDescription,
	"fetchzip":        fetcherDescription,
	"fetchgit":        fetcherDescription,
	"fetchFromGitHub": fetcherDescription,
	"fetchFromGitLab": fetcherDescription,

	"runCommand": usage("runCommand name env script") + "Builds a derivation by running the shell code in `script`, " +
		"which must create `$out`. `env` holds environment variables and attributes such as `nativeBuildInputs`.",
	"runCommandLocal": usage("runCommandLocal name env script") + "Like `runCommand`, but always builds on this machine " +
		"and never asks a binary cache. For commands that take less time than a download.",
	"runCommandCC": usage("runCommandCC name env script") + "Like `runCommand`, with a C compiler.",

	"writeText":     usage("writeText name text") + "Writes `text` to a file in the store.",
	"writeTextDir":  usage("writeTextDir path text") + "Writes `text` to `$out/path`, such as `share/my-file`.",
	"writeTextFile": usage("writeTextFile { name, text, executable ? false, destination ? \"\", ... }") + "Writes `text` to a file in the store.",
	"writeScript":   usage("writeScript name text") + "Writes `text` to an executable file in the store. It adds no `#!` line.",
	"writeScriptBin": usage("writeScriptBin name text") + "Writes `text` to the executable file `$out/bin/name`. " +
		"It adds no `#!` line.",
	"writeShellScript": usage("writeShellScript name text") + "Writes a bash script to an executable file in the store. " +
		"It adds the `#!` line and checks the syntax.",
	"writeShellScriptBin": usage("writeShellScriptBin name text") + "Writes a bash script to `$out/bin/name`. " +
		"It adds the `#!` line and checks the syntax.",
	"writeShellApplication": usage("writeShellApplication { name, text, runtimeInputs ? [ ], ... }") + "Writes a bash script to `$out/bin/name`, " +
		"with `runtimeInputs` on its `PATH`. It sets `errexit`, `nounset` and `pipefail`, and the build runs ShellCheck.",

	"symlinkJoin": usage("symlinkJoin { name, paths, postBuild ? \"\", ... }") + "Builds a derivation that symlinks the contents of the given packages together.",
	"buildEnv":    usage("buildEnv { name, paths, pathsToLink ? [ \"/\" ], ... }") + "Builds an environment derivation that merges the given packages.",
	"linkFarm":    usage("linkFarm name entries") + "Builds a directory of symlinks. `entries` maps each name to its target, or is a list of `{ name, path }`.",
	"replaceVars": usage("replaceVars file { name = value; }") + "Copies `file` and replaces each `@name@` with its value. The build fails if one is left over.",

	"formats.json": usage("formats.json { }") + formatDescription,
	"formats.toml": usage("formats.toml { }") + formatDescription,
	"formats.yaml": usage("formats.yaml { }") + formatDescription,
	"formats.ini":  usage("formats.ini { ... }") + formatDescription,

	"dockerTools.buildImage":         usage("dockerTools.buildImage { name, tag ? null, copyToRoot ? null, config ? null, ... }") + "Builds a container image with a single layer.",
	"dockerTools.buildLayeredImage":  usage("dockerTools.buildLayeredImage { name, contents ? [ ], config ? { }, ... }") + "Builds a container image that spreads the store paths over many layers, so that images share them.",
	"dockerTools.streamLayeredImage": usage("dockerTools.streamLayeredImage { name, contents ? [ ], config ? { }, ... }") + "Builds a script that prints a layered container image, so that the image itself is not in the store.",
	"testers.runNixOSTest":           usage("testers.runNixOSTest { name, nodes, testScript, ... }") + "Runs a test in virtual machines. `nodes` are NixOS configurations and `testScript` is Python.",

	"appendOverlays": usage("appendOverlays overlays") + "Returns this package set with more overlays. It evaluates nixpkgs again.",
	"path":           "The source directory of this nixpkgs.",

	"stdenv.hostPlatform":           "The platform that the packages run on.",
	"stdenv.hostPlatform.system":    "The platform that the packages run on, as Nix names it, such as `x86_64-linux`.",
	"stdenv.hostPlatform.isLinux":   "Whether the packages run on Linux.",
	"stdenv.hostPlatform.isDarwin":  "Whether the packages run on macOS or another Darwin.",
	"stdenv.hostPlatform.isx86_64":  "Whether the packages run on a 64-bit x86 processor.",
	"stdenv.hostPlatform.isAarch64": "Whether the packages run on a 64-bit ARM processor.",
	"stdenv.cc":                     "The C compiler of the standard environment, with its wrapper.",
}

func usage(call string) string { return "```nix\n" + call + "\n```\n\n" }

const (
	fetcherDescription = "Source fetcher function; produces a fixed-output derivation."
	formatDescription  = "Returns a set with `type`, an option type for the settings, and `generate name value`, which writes them to a file."
)

// Wellknown returns the curated Doc for a stable non-derivation nixpkgs
// attribute, or ok=false. Callers should consult it only when the dataset lookup
// misses: it describes what the attribute is, never a version, and must not be
// attributed to any channel.
func Wellknown(attr string) (*Doc, bool) {
	desc, ok := wellknownDescriptions[attr]
	if !ok {
		return nil, false
	}
	return &Doc{Attr: attr, Description: desc}, true
}

// WellknownNames returns the curated names with a single part in ascending
// order, so bare-name completion under `with pkgs;` can offer those whose name
// carries the typed prefix. It allocates a fresh slice on each call.
func WellknownNames() []string {
	names := make([]string, 0, len(wellknownDescriptions))
	for name := range wellknownDescriptions {
		if !strings.Contains(name, ".") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
