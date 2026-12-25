package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scriptpath"
)

func missingCommandsOf(p *passedTester, name string) (found []protocolDiagnostic) {
	p.Helper()
	p.wait()
	for _, d := range settled(p.T, p.handler, p.uri(name)) {
		if d.Code == scriptpath.CodeMissingCommand {
			found = append(found, d)
		}
	}
	return found
}

const backupUnit = `{ pkgs, ... }: {
  systemd.services.backup = {
    path = [
      pkgs.iputils
    ];
    script = ''
      arping -c 1 host
      curl -f http://host
      grep x y
    '';
  };
}
`

func TestCommandHover(t *testing.T) {
	p := newPassedTester(t, map[string]string{"a.nix": backupUnit})
	for marked, want := range map[string]string{
		"arp▮ing": "`arping` is from `iputils`, listed in `path` at [a.nix:4](",
		"gr▮ep x": "`grep` is from `gnugrep`, which NixOS adds to the `path` of every service",
	} {
		if got := p.hover("a.nix", marked); !strings.Contains(got, want) {
			t.Errorf("%s: hover is %q, want %q", marked, got, want)
		}
	}
	for _, marked := range []string{"cu▮rl -f", "-c 1 ho▮st"} {
		if got := p.hover("a.nix", marked); strings.Contains(got, " is from ") || strings.Contains(got, " is in ") {
			t.Errorf("%s: hover is %q", marked, got)
		}
	}
}

func TestMissingCommand(t *testing.T) {
	p := newPassedTester(t, map[string]string{"a.nix": backupUnit, "b.nix": "{ }"})
	p.open("a.nix")
	found := missingCommandsOf(p, "a.nix")
	if len(found) != 1 || !strings.Contains(found[0].Message, "curl") || found[0].Range.Start.Line != 7 {
		t.Fatalf("got %+v", found)
	}
	if got := titles(actionsFor(t, p.handler, p.uri("a.nix"), found[0])); !slices.Contains(got, "Ignore missing-command here (quickfix)") {
		t.Errorf("actions are %q", got)
	}
	p.edit("a.nix", strings.Replace(backupUnit, "    script =", "    # nixls: ignore missing-command\n    script =", 1))
	if found := missingCommandsOf(p, "a.nix"); len(found) > 0 {
		t.Errorf("the comment does not silence %+v", found)
	}
	p.edit("a.nix", backupUnit)
	if found := missingCommandsOf(p, "a.nix"); len(found) != 1 {
		t.Errorf("it does not come back: %+v", found)
	}
}

// Another module can add to the path of the service.
func TestMissingCommandElsewhere(t *testing.T) {
	const adds = "{ pkgs, ... }: { systemd.services.backup.path = [ pkgs.curl ]; }"
	p := newPassedTester(t, map[string]string{"a.nix": backupUnit, "b.nix": adds})
	p.open("a.nix")
	p.open("b.nix")
	if found := missingCommandsOf(p, "a.nix"); len(found) > 0 {
		t.Errorf("b.nix adds curl: %+v", found)
	}
	p.edit("b.nix", "{ }")
	if found := missingCommandsOf(p, "a.nix"); len(found) != 1 {
		t.Errorf("b.nix no longer adds curl: %+v", found)
	}
	p.edit("b.nix", adds)
	if found := missingCommandsOf(p, "a.nix"); len(found) > 0 {
		t.Errorf("b.nix adds curl again: %+v", found)
	}
}
