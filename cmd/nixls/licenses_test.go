package main

import (
	"strings"
	"testing"
)

// nixls holds text from these projects, so whoever gets the binary gets their licenses.
func TestLicenses(t *testing.T) {
	text := licenses()
	for _, want := range []string{
		"== systemd\n", "== Nix and Lix\n", "== nixpkgs\n",
		"GNU LESSER GENERAL PUBLIC LICENSE", "END OF TERMS AND CONDITIONS",
		"Eelco Dolstra and the Nixpkgs/NixOS contributors",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the licenses lack %q", want)
		}
	}
}
