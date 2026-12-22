// Package drvattrs knows the attributes that the package builders and fetchers of
// nixpkgs take, such as buildInputs of stdenv.mkDerivation. It finds the call a
// position is in, and describes or completes the attributes of that call.
package drvattrs

import (
	_ "embed"
	"slices"
	"strings"
)

// Attr describes one attribute.
type Attr struct {
	Name string
	// Type is a short phrase for a person to read, not a Nix type.
	Type    string
	Summary string
	// Default and Example are Nix expressions, or empty.
	Default, Example string
	Required         bool
}

// tables returns the attributes builder takes, its own ones first. When a name is
// in several tables, the first one counts.
func tables(builder string) [][]Attr {
	switch builder {
	case "mkDerivation", "overrideAttrs":
		return [][]Attr{derivationAttrs, phaseAttrs}
	case "buildGoModule":
		return [][]Attr{goAttrs, derivationAttrs, phaseAttrs}
	case "buildRustPackage":
		return [][]Attr{rustAttrs, derivationAttrs, phaseAttrs}
	case "buildNpmPackage":
		return [][]Attr{npmAttrs, derivationAttrs, phaseAttrs}
	case "buildPythonPackage", "buildPythonApplication":
		return [][]Attr{pythonAttrs, derivationAttrs, phaseAttrs}
	case "mkShell":
		return [][]Attr{shellAttrs, derivationAttrs}
	case "runCommand":
		return [][]Attr{derivationAttrs}
	case "runCommandWith":
		return [][]Attr{runCommandWithAttrs}
	case "writeShellApplication":
		return [][]Attr{shellApplicationAttrs}
	case "fetchurl":
		return [][]Attr{urlAttrs, hashAttrs, nameAttrs, fetchurlAttrs, fetchAttrs, curlAttrs}
	case "fetchzip":
		return [][]Attr{urlAttrs, hashAttrs, nameAttrs, fetchzipAttrs, fetchAttrs, curlAttrs}
	case "fetchpatch":
		return [][]Attr{urlAttrs, hashAttrs, nameAttrs, fetchpatchAttrs, fetchAttrs, curlAttrs}
	case "fetchgit":
		return [][]Attr{fetchgitAttrs, refAttrs, hashAttrs, nameAttrs, gitAttrs, fetchAttrs}
	case "fetchFromGitHub":
		return [][]Attr{forgeAttrs, refAttrs, hashAttrs, nameAttrs, githubAttrs, gitAttrs, fetchAttrs}
	case "fetchFromGitea":
		return [][]Attr{giteaAttrs, forgeAttrs, refAttrs, hashAttrs, nameAttrs, gitAttrs, fetchAttrs}
	case "fetchFromCodeberg":
		return [][]Attr{forgeAttrs, refAttrs, hashAttrs, nameAttrs, gitAttrs, fetchAttrs}
	case "fetchFromGitLab":
		return [][]Attr{forgeAttrs, refAttrs, hashAttrs, nameAttrs, gitlabAttrs, gitAttrs, fetchAttrs}
	case "fetchFromSourcehut":
		return [][]Attr{forgeAttrs, refAttrs, hashAttrs, nameAttrs, sourcehutAttrs, fetchAttrs}
	case "fetchPypi":
		return [][]Attr{pypiAttrs, hashAttrs}
	case "fetchCrate":
		return [][]Attr{crateAttrs, hashAttrs, nameAttrs, fetchAttrs}
	case "fetchsvn":
		return [][]Attr{svnAttrs, hashAttrs, nameAttrs}
	case "fetchhg":
		return [][]Attr{hgAttrs, hashAttrs, nameAttrs}
	}
	return nil
}

// canonical returns the builder whose attributes name takes.
func canonical(name string) string {
	switch name {
	case "mkShellNoCC":
		return "mkShell"
	case "runCommandLocal", "runCommandCC":
		return "runCommand"
	case "fetchpatch2":
		return "fetchpatch"
	case "fetchFromForgejo":
		return "fetchFromGitea"
	}
	if strings.HasPrefix(name, "buildGo") && strings.HasSuffix(name, "Module") {
		return "buildGoModule" // buildGo124Module and the like
	}
	if name == "overrideAttrs" || tables(name) == nil {
		return ""
	}
	return name
}

// tablesAt returns the attributes of the set at path in the arguments of builder.
func tablesAt(builder string, path []string) [][]Attr {
	if len(path) == 0 {
		return tables(builder)
	}
	if _, ok := lookup(builder, path[:1]); !ok {
		return nil
	}
	name, rest := path[0], path[1:]
	if name == "derivationArgs" {
		return tablesAt("mkDerivation", rest)
	}
	if len(rest) > 0 {
		return nil
	}
	switch name {
	case "meta":
		return [][]Attr{metaAttrs}
	case "passthru":
		return [][]Attr{passthruAttrs}
	case "cargoLock":
		return [][]Attr{cargoLockAttrs}
	case "env":
		if builder == "buildGoModule" {
			return [][]Attr{goEnvAttrs, envAttrs}
		}
		return [][]Attr{envAttrs}
	}
	return nil
}

func lookup(builder string, path []string) (Attr, bool) {
	if len(path) == 0 {
		return Attr{}, false
	}
	last := len(path) - 1
	for _, table := range tablesAt(builder, path[:last]) {
		for _, attr := range table {
			if attr.Name == path[last] {
				return attr, true
			}
		}
	}
	return Attr{}, false
}

// Hover describes the attribute at path in the arguments of builder, in Markdown.
func Hover(builder string, path []string) (markdown string, ok bool) {
	attr, ok := lookup(builder, path)
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString("**" + attr.Name + "** `" + attr.Type + "`")
	if attr.Required {
		b.WriteString(", required")
	}
	b.WriteString("\n\n" + attr.Summary)
	if attr.Default != "" {
		b.WriteString("\n\nDefault: `" + attr.Default + "`")
	}
	if attr.Example != "" {
		b.WriteString("\n\n```nix\n" + attr.Name + " = " + attr.Example + ";\n```")
	}
	return b.String(), true
}

// licenses holds the names in lib.licenses, sorted, one to a line. The old names
// without Only or Plus, such as gpl3, are left out.
//
//go:embed licenses.txt
var licenses string

// Complete returns the attributes that can be added to the set at path and start
// with prefix, leaving out the ones in alreadySet. For the path of a license it
// returns the names in lib.licenses, which have no summary.
func Complete(builder string, path []string, prefix string, alreadySet []string) []Attr {
	var found []Attr
	if isLicense(path) {
		if _, ok := lookup(builder, path); !ok {
			return nil
		}
		for name := range strings.Lines(licenses) {
			if strings.HasPrefix(name, prefix) {
				found = append(found, Attr{Name: strings.TrimSpace(name), Type: "license"})
			}
		}
		return found
	}
	seen := map[string]bool{}
	for _, name := range alreadySet {
		seen[name] = true
	}
	for _, table := range tablesAt(builder, path) {
		for _, attr := range table {
			if strings.HasPrefix(attr.Name, prefix) && !seen[attr.Name] {
				seen[attr.Name] = true
				found = append(found, attr)
			}
		}
	}
	return slices.Clip(found)
}

// isLicense reports whether path leads to meta.license.
func isLicense(path []string) bool {
	n := len(path)
	return n > 1 && path[n-2] == "meta" && path[n-1] == "license"
}
