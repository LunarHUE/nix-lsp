package units

import (
	"slices"
	"strings"
	"testing"
)

func TestKnown(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(knownText, "\n"), "\n")
	if len(lines) < 1000 || !slices.IsSorted(lines) {
		t.Fatalf("known.txt has %d lines, sorted: %t", len(lines), slices.IsSorted(lines))
	}
	for _, name := range slices.Concat(lines, Targets, []string{
		"sshd.service", "sshd-keygen.service", "nfsdcld.service", "samba-smbd.service", "nix-daemon.socket",
		"systemd-tmpfiles-setup.service", "systemd-udevd.service", "docker.service", "k3s.service",
	}) {
		if !Known(name) {
			t.Errorf("%s is not known", name)
		}
	}
	for _, name := range []string{"", "a.service", "sshd.servic", "zzz.timer", "shd.service", "~.service"} {
		if Known(name) {
			t.Errorf("%q is known", name)
		}
	}
}
