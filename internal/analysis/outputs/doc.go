// Package outputs finds where a flake defines its own outputs and where files
// refer to them, so that `self.nixosModules.foo` leads to its definition.
//
// It reads one file at a time and never touches the disk. Whatever needs
// evaluation gives no answer, because a wrong jump is worse than none.
package outputs

import (
	"slices"
	"strings"
)

// AnySystem stands for a system in an output path that only evaluation can tell,
// as in `packages.${system}.hello`. No attribute can be written with this name
// without escaping it.
const AnySystem = "${system}"

// perSystem lists the outputs that have a system as their second name.
var perSystem = []string{
	"apps", "bundlers", "checks", "defaultApp", "defaultBundler", "defaultPackage",
	"devShell", "devShells", "formatter", "legacyPackages", "packages",
}

// PerSystem reports whether a flake output with this name has a system as the next name.
func PerSystem(name string) bool { return isPerSystem(name) }

// Standard reports whether name is one of the outputs that Nix and its tools know.
func Standard(name string) bool {
	switch name {
	case "darwinConfigurations", "homeConfigurations", "hydraJobs", "nixosConfigurations", "nixosModules", "overlays", "templates":
		return true
	}
	return isPerSystem(name)
}

func isPerSystem(name string) bool { return slices.Contains(perSystem, name) }

var (
	cpus = []string{"x86_64", "aarch64", "i686", "armv5tel", "armv6l", "armv7l", "armv7a", "riscv64", "riscv32", "powerpc64le", "powerpc64", "loongarch64", "mips64el", "mipsel", "s390x"}
	oses = []string{"linux", "darwin", "freebsd", "openbsd", "netbsd", "windows"}
)

// isSystem reports whether name can be a system: AnySystem or `x86_64-linux`.
func isSystem(name string) bool {
	cpu, os, _ := strings.Cut(name, "-")
	return name == AnySystem || slices.Contains(cpus, cpu) && slices.Contains(oses, os)
}

// sameName compares two names of output paths. AnySystem equals every system.
func sameName(a, b string) bool {
	return a == b || (a == AnySystem || b == AnySystem) && isSystem(a) && isSystem(b)
}

// SamePath compares two output paths. AnySystem in one equals every system in the other.
func SamePath(a, b []string) bool { return slices.EqualFunc(a, b, sameName) }
