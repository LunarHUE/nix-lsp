package flakeref

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
)

// find.go looks a name up in the same places as Nix.

// Answer says whether a flake has an output.
type Answer int

const (
	// Unsure is for a flake that cannot be read well enough.
	Unsure Answer = iota
	Absent
	Found
)

var sets = map[Kind][]string{
	Package:  {"packages", "legacyPackages"},
	Shell:    {"devShells", "packages", "legacyPackages"},
	App:      {"apps", "packages", "legacyPackages"},
	Template: {"templates"},
	NixOS:    {"nixosConfigurations"},
	Darwin:   {"darwinConfigurations"},
	Home:     {"homeConfigurations"},
}

// Find returns the full path of the output that r names in flake. The last names of
// it are r.Names.
func (r Ref) Find(flake *outputs.Reader) (path []string, answer Answer) {
	if r.Kind != Any {
		return r.find(flake, r.Kind)
	}
	// Any command may get r, so only one output may have these names. Flakes often compute
	// the names of their machines, and a name on its own seldom means a machine. So an
	// unknown machine does not count.
	answer = Absent
	for _, kind := range []Kind{Package, Shell, App, Template, NixOS, Darwin, Home} {
		p, a := r.find(flake, kind)
		if a == Unsure && len(sets[kind]) == 1 {
			continue
		}
		if a == Unsure || a == Found && answer == Found && !slices.Equal(p, path) {
			return nil, Unsure
		}
		if a == Found {
			path, answer = p, Found
		}
	}
	return path, answer
}

func (r Ref) find(flake *outputs.Reader, kind Kind) (path []string, answer Answer) {
	has := func(path []string) Answer {
		switch found, known := flake.Locate(path); {
		case len(found) > 0:
			return Found
		case known:
			return Absent
		}
		return Unsure
	}
	if kind == Literal || r.Absolute || len(r.Names) > 1 && outputs.Standard(r.Names[0]) {
		return r.Names, has(r.Names[:1])
	}
	system := r.System
	if system == "" {
		system = AnySystem
	}
	answer = Absent
	for _, set := range sets[kind] {
		at := []string{set}
		if outputs.PerSystem(set) {
			at = append(at, system)
		}
		at = append(at, r.Names...)
		switch has(at[:len(at)-len(r.Names)+1]) {
		case Unsure:
			return nil, Unsure
		case Found:
			if answer == Found {
				return nil, Unsure // Nix takes the first that has all the names
			}
			path, answer = at, Found
			if len(r.Names) == 1 {
				return path, Found
			}
		}
	}
	if answer == Absent && len(sets[kind]) > 1 {
		return r.Names, has(r.Names[:1])
	}
	return path, answer
}
