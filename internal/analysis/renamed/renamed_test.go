package renamed

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
)

func TestLookup(t *testing.T) {
	for _, tt := range []struct {
		system System
		state  int
		path   string
		want   Entry
	}{
		// Home Manager renamed it in 25.11 and removed it in 26.11.
		{HomeManager, 2, "programs.git.userName", Entry{}},
		{HomeManager, 3, "programs.git.userName", Entry{Kind: Renamed, Text: "programs.git.settings.user.name"}},
		{HomeManager, 4, "programs.git.userName", Entry{Kind: Renamed, Text: "programs.git.settings.user.name"}},
		{HomeManager, 5, "programs.git.userName", Entry{Kind: Removed, Text: "Use `programs.git.settings.user.name` instead."}},
		{NixOS, 6, "programs.git.userName", Entry{}},
		{NixOS, 0, "sound.enable", Entry{}},
		{NixOS, 6, "fonts.enableFontDir", Entry{Kind: Renamed, Text: "fonts.fontDir.enable", Shared: true}},
		{NixOS, 1, "hardware.opengl.package32", Entry{Kind: Renamed, Text: "hardware.graphics.package32"}},
		{NixOS, 1, "nix.chrootDirs", Entry{Kind: Renamed, Text: "nix.settings.extra-sandbox-paths"}},
		{NixOS, 1, "hardware.opengl.package3", Entry{}},
		{NixOS, 1, "", Entry{}},
		{NixOS, 1, "zzz.zzz", Entry{}},
	} {
		if got := Lookup(tt.system, tt.state, tt.path); got != tt.want {
			t.Errorf("Lookup(%v, %d, %q) = %+v, want %+v", tt.system, tt.state, tt.path, got, tt.want)
		}
	}
}

func TestMaxNames(t *testing.T) {
	for line := range strings.Lines(table()) {
		// A dot in a quoted name only makes the count larger.
		if path, _, _ := strings.Cut(line, "\t"); strings.Count(path, ".")+1 >= MaxNames {
			t.Errorf("%s has too many names", path)
		}
	}
}

func TestReleasesOf(t *testing.T) {
	const nixos, home = `"type":"github","owner":"NixOS","repo":"nixpkgs"`, `"type":"github","owner":"nix-community","repo":"home-manager"`
	input := func(name, source, ref, date string) string {
		at, err := time.Parse(time.DateOnly, date)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`"%s": {"original": {%s%s}, "locked": {%s, "rev": "x", "lastModified": %d}}`, name, source, ref, source, at.Unix())
	}
	for _, tt := range []struct {
		name  string
		nodes []string
		want  Releases
	}{
		{"unstable", []string{input("nixpkgs", nixos, `,"ref":"nixos-unstable"`, "2026-06-15")}, Releases{NixOS: 4}},
		{"release", []string{input("nixpkgs", nixos, `,"ref":"nixos-25.11"`, "2026-06-15")}, Releases{NixOS: 3}},
		{"release before it is out", []string{input("nixpkgs", nixos, `,"ref":"nixos-25.11"`, "2025-11-28")}, Releases{NixOS: 2}},
		{"small and darwin", []string{input("a", nixos, `,"ref":"nixos-26.05-small"`, "2026-12-20"), input("b", nixos, `,"ref":"nixpkgs-26.11-darwin"`, "2026-12-20")}, Releases{NixOS: 4}},
		{"no ref", []string{input("nixpkgs", nixos, "", "2027-06-15"), input("hm", home, "", "2026-12-10")}, Releases{NixOS: 6, HomeManager: 5}},
		{"home manager release", []string{input("hm", home, `,"ref":"release-25.05"`, "2026-12-10")}, Releases{HomeManager: 2}},
		{"too old", []string{input("nixpkgs", nixos, `,"ref":"nixos-24.05"`, "2024-12-15")}, Releases{}},
		{"one of two too old", []string{input("a", nixos, `,"ref":"nixos-24.05"`, "2024-12-15"), input("b", nixos, `,"ref":"nixos-unstable"`, "2026-12-15")}, Releases{}},
		{"pinned", []string{input("nixpkgs", nixos, `,"rev":"abc"`, "2026-06-15")}, Releases{}},
		{"pinned on the side", []string{input("nixpkgs", nixos, `,"ref":"nixos-unstable"`, "2026-06-15"), input("old", nixos, `,"rev":"abc"`, "2022-06-15")}, Releases{NixOS: 4}},
		{"unknown branch", []string{input("nixpkgs", nixos, `,"ref":"staging-next"`, "2026-06-15")}, Releases{}},
		{"fork", []string{input("nixpkgs", `"type":"github","owner":"me","repo":"nixpkgs"`, `,"ref":"nixos-unstable"`, "2026-06-15")}, Releases{}},
		{"fork beside it", []string{input("nixpkgs", `"type":"github","owner":"me","repo":"nixpkgs"`, "", "2026-06-15"), input("b", nixos, `,"ref":"nixos-unstable"`, "2026-06-15")}, Releases{}},
		{"channel", []string{input("nixpkgs", `"type":"tarball","url":"https://channels.nixos.org/nixos-26.05/nixexprs.tar.xz"`, "", "2026-06-15")}, Releases{NixOS: 4}},
		{"git", []string{input("nixpkgs", `"type":"git","url":"https://github.com/NixOS/nixpkgs"`, `,"ref":"nixos-unstable"`, "2026-06-15")}, Releases{NixOS: 4}},
		{"indirect", []string{input("nixpkgs", `"type":"indirect","id":"nixpkgs"`, "", "2026-06-15")}, Releases{}},
	} {
		inputs, nodes := "", ""
		for i, node := range tt.nodes {
			name, _, _ := strings.Cut(node[1:], `"`)
			if i > 0 {
				inputs, nodes = inputs+",", nodes+","
			}
			inputs += fmt.Sprintf(`"%s":"%s"`, name, name)
			nodes += node
		}
		lock, err := flake.ParseLock([]byte(`{"version":7,"root":"root","nodes":{"root":{"inputs":{` + inputs + `}},` + nodes + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := ReleasesOf(lock); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
	if got := ReleasesOf(nil); got != (Releases{}) {
		t.Errorf("no lock: %+v", got)
	}
}

func BenchmarkLookup(b *testing.B) {
	for b.Loop() {
		Lookup(NixOS, 6, "services.nginx.enable")
	}
}
