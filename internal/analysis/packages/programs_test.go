package packages

import (
	"slices"
	"testing"
)

func TestProgramsOf(t *testing.T) {
	for attr, names := range map[string][]string{
		"iputils": {"arping", "ping"}, "coreutils": {"ls", "cat", "sha256sum"}, "util-linux": {"flock", "runuser"},
		"systemd": {"systemctl", "journalctl"}, "gnugrep": {"grep", "egrep"}, "shadow": {"gpasswd", "useradd"},
		"unixtools.xxd": {"xxd"}, "findutils": {"find", "xargs"}, "xz": {"xz", "unxz"},
	} {
		p := ProgramsOf(attr)
		for _, name := range names {
			if p == nil {
				t.Errorf("no programs of %s", attr)
			} else if always, sometimes := p.Has(name); !always || !sometimes {
				t.Errorf("%s has %s: %v, %v", attr, name, always, sometimes)
			}
		}
	}
	if always, sometimes := ProgramsOf("jq").Has("yq"); always || sometimes {
		t.Error("jq has yq")
	}
	if ProgramsOf("no-such-package") != nil || ProgramsOf("#") != nil {
		t.Error("programs of nothing")
	}
}

// Has needs sorted names, and every line a known package.
func TestProgramTable(t *testing.T) {
	if len(programTable()) < 300 {
		t.Errorf("%d packages", len(programTable()))
	}
	for attr, p := range programTable() {
		if !slices.IsSorted(p.always) || !slices.IsSorted(p.sometimes) {
			t.Errorf("the programs of %s are not sorted", attr)
		}
		if name := SplitAttr(attr)[0]; !Known(name) {
			t.Errorf("nixpkgs has no %s", name)
		}
	}
}

func TestProviders(t *testing.T) {
	for program, want := range map[string][]string{
		"arping": {"iputils"}, "jq": {"jq"}, "git": {"git"}, "ip": {"iproute2"}, "gpasswd": {"shadow"},
		"ps": {"procps"}, "logger": {"inetutils", "util-linux"}, "no-such-command": nil,
	} {
		if got := Providers(program); !slices.Equal(got, want) {
			t.Errorf("Providers(%q) = %q, want %q", program, got, want)
		}
	}
}
