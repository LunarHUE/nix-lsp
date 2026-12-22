// Package syntaxtest gives tests a fixed set of checked-in Nix files to mutate.
package syntaxtest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Sample is one valid Nix file.
type Sample struct {
	Name string
	Src  []byte
}

// Samples returns the sample files, always in the same order.
// examples/nixos/configuration.nix is not one: it changes too often.
func Samples(t testing.TB) []Sample {
	t.Helper()
	_, self, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(self), "..", "..", "..")
	var samples []Sample
	for _, name := range []string{
		"examples/demo/demo.nix",
		"examples/demo/flake.nix",
		"examples/demo/lib.nix",
		"examples/iso/flake.nix",
		"examples/iso/iso.nix",
		"examples/monorepo/flake.nix",
		"examples/monorepo/lib/helpers.nix",
		"examples/monorepo/modules/service.nix",
		"examples/monorepo/pkgs/cli/default.nix",
		"examples/nixos/flake.nix",
		"examples/scripts/flake.nix",
		"examples/scripts/module.nix",
		"examples/scripts/scripts.nix",
		"testdata/workspaces/minimal-flake/flake.nix",
	} {
		src, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, Sample{name, src})
	}
	return samples
}
