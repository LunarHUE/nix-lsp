package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

var linkOf = regexp.MustCompile(`\[([^]]*)\]\([^)]*\)`)

// settingsIn returns the part of a hover about the other places that set the option, with
// only the text of each link.
func settingsIn(hover *Hover) string {
	if hover == nil {
		return ""
	}
	text := linkOf.ReplaceAllString(hover.Contents.Value, "$1")
	for _, start := range []string{"Also set in:", "This line has "} {
		if i := strings.Index(text, start); i >= 0 {
			text, _, _ = strings.Cut(text[i:], "\n\n---")
			return strings.ReplaceAll(strings.TrimSpace(text), `\_`, "_")
		}
	}
	return ""
}

const lowestWins = "The lowest number wins, and a plain value has 100."

func TestHoverOtherSettings(t *testing.T) {
	type files = map[string]string
	both := "{ imports = [ ./a.nix ./b.nix ]; }"
	for _, tc := range []struct {
		name  string
		files files
		want  []string // the lines
	}{
		{"the other one wins", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }:\n{ my.web.port = lib.mkForce 443; }",
		}, []string{"Also set in:", "- b.nix:2: `443`, `mkForce` (50), wins over this line"}},
		{"this one wins", files{
			"default.nix": both,
			"a.nix":       "{ my = { web = { po|rt = 80; }; }; }",
			"b.nix":       "{ lib, ... }: { config = { my.web.port = lib.mkDefault 443; }; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkDefault` (1000), loses to this line"}},
		{"numbers", files{
			"default.nix": "{ lib, ... }: { imports = [ ./a.nix ./b.nix ]; my.web.port = lib.mkVMOverride 1; a.b = 1; }",
			"a.nix":       "{ lib, ... }: { my.web.po|rt = lib.mkOverride 1100 80; }",
			"b.nix":       "{ lib, ... }: with lib; { my.web.port = mkOptionDefault 443; }",
		}, []string{"Also set in:", "- default.nix:1: `1`, `mkVMOverride` (10), wins over this line", "- b.nix:1: `443`, `mkOptionDefault` (1500), loses to this line", "", "This line has `mkOverride 1100`. " + lowestWins}},
		{"equal ones may merge", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, plain (100)"}},
		{"only this line", files{
			"a.nix": "{ lib, ... }: { my.web.po|rt = lib.mkForce 80; }",
		}, []string{"This line has `mkForce` (50). " + lowestWins}},
		{"only this line, and plain", files{"a.nix": "{ my.web.po|rt = 80; }"}, nil},
		{"a condition", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, config, ... }: { config = lib.mkIf config.x.y { my.web.port = lib.mkForce 443; }; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkForce` (50), conditional"}},
		{"a condition on the value, and one here", files{
			"default.nix": "{ imports = [ ./a.nix ./b.nix ./c.nix ./d.nix ]; }",
			"a.nix":       "{ lib, ... }: { my.web.po|rt = lib.mkIf true (lib.mkForce 80); }",
			"b.nix":       "{ lib, ... }: { my.web.port = lib.mkIf true 443; }",
			"c.nix":       "{ lib, ... }: lib.optionalAttrs true { my.web.port = 1; }",
			"d.nix":       "{ lib, ... }: { x.y = 1; } // (if true then { my.web.port = 2; } else { })",
		}, []string{"Also set in:", "- b.nix:1: `443`, plain (100), conditional", "- c.nix:1: `1`, plain (100), conditional", "- d.nix:1: `2`, plain (100), conditional", "", "This line has `mkForce` (50). " + lowestWins}},
		{"hidden by an update", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; } // { my.db.port = 1; }",
		}, nil},
		{"two machines", files{
			"flake.nix": "{ outputs = { nixpkgs, ... }: { nixosConfigurations.a = nixpkgs.lib.nixosSystem { modules = [ ./a.nix ]; }; nixosConfigurations.b = nixpkgs.lib.nixosSystem { modules = [ ./b.nix ]; }; }; }",
			"a.nix":     "{ my.web.po|rt = 80; }",
			"b.nix":     "{ lib, ... }: { my.web.port = lib.mkForce 443; }",
		}, nil},
		{"what machines share does not know who wins", files{
			"flake.nix":  "{ outputs = { nixpkgs, ... }: { nixosConfigurations.a = nixpkgs.lib.nixosSystem { modules = [ ./a.nix ./common.nix ]; }; nixosConfigurations.b = nixpkgs.lib.nixosSystem { modules = [ ./common.nix ]; }; }; }",
			"common.nix": "{ my.web.po|rt = 80; }",
			"a.nix":      "{ lib, ... }: { my.web.port = lib.mkForce 443; }",
		}, []string{"Also set in:", "- a.nix:1: `443`, `mkForce` (50)"}},
		{"a machine knows what it shares", files{
			"flake.nix":  "{ outputs = { nixpkgs, ... }: { nixosConfigurations.a = nixpkgs.lib.nixosSystem { modules = [ ./a.nix ./common.nix ]; }; nixosConfigurations.b = nixpkgs.lib.nixosSystem { modules = [ ./common.nix ]; }; }; }",
			"common.nix": "{ my.web.port = 80; }",
			"a.nix":      "{ lib, ... }: { my.web.po|rt = lib.mkForce 443; }",
		}, []string{"Also set in:", "- common.nix:1: `80`, plain (100), loses to this line", "", "This line has `mkForce` (50). " + lowestWins}},
		{"modules in the list, and a list with a name", files{
			"flake.nix": "{ outputs = { nixpkgs, ... }: let common = [ ./a.nix ]; in { nixosConfigurations.a = nixpkgs.lib.nixosSystem { modules = common ++ [\n ({ lib, ... }: { my.web.port = lib.mkForce 443; }) ]; }; }; }",
			"a.nix":     "{ my.web.po|rt = 80; }",
		}, []string{"Also set in:", "- flake.nix:2: `443`, `mkForce` (50), wins over this line"}},
		{"an import that depends", files{
			"default.nix": "{ lib, ... }: { imports = [ ./a.nix ] ++ lib.optional true ./b.nix; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }: { my.web.port = lib.mkForce 443; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkForce` (50), conditional"}},
		{"imports for two reasons", files{
			"default.nix": "{ lib, system, ... }: { imports = lib.optionals system.isDarwin [ ./a.nix ] ++ lib.optional system.isLinux ./b.nix ++ lib.optional system.isLinux { my.web.port = 1; }; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, nil},
		{"imports for one reason", files{
			"default.nix": "{ lib, x, ... }: { imports = lib.optionals x [ ./a.nix ./b.nix ]; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }: { my.web.port = lib.mkForce 443; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkForce` (50), wins over this line"}},
		{"one import or the other", files{
			"default.nix": "{ x, ... }: { imports = [ (if x then ./a.nix else ./b.nix) ]; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, nil},
		{"a machine by name", files{
			"flake.nix":            "{ outputs = { nixpkgs, ... }: let host = name: nixpkgs.lib.nixosSystem { modules = [ ./common.nix (./hosts + \"/${name}\") ]; }; in { nixosConfigurations = { a = host \"a\"; b = host \"b\"; }; }; }",
			"common.nix":           "{ my.web.port = 1; }",
			"hosts/a/default.nix":  "{ imports = [ ./net.nix ]; my.web.po|rt = 80; }",
			"hosts/a/net.nix":      "{ lib, ... }: { my.web.port = lib.mkDefault 81; }",
			"hosts/b/default.nix":  "{ my.web.port = 443; }",
			"hosts/b/hardware.nix": "{ my.web.port = 444; }",
		}, []string{"Also set in:", "- common.nix:1: `1`, plain (100)", "- hosts/a/net.nix:1: `81`, `mkDefault` (1000), loses to this line"}},
		{"files of machines by name", files{
			"default.nix":         "{ nixpkgs }: let host = name: nixpkgs.lib.nixosSystem { modules = [ ./${name}/configuration.nix ] ++ nixpkgs.lib.optional (builtins.pathExists ./${name}/disk.nix) ./${name}/disk.nix; }; in map host [ \"a\" \"b\" ]",
			"a/configuration.nix": "{ my.web.po|rt = 80; }",
			"a/disk.nix":          "{ my.web.port = 81; }",
			"b/disk.nix":          "{ my.web.port = 82; }",
		}, []string{"Also set in:", "- a/disk.nix:1: `81`, plain (100), conditional"}},
		{"a virtual machine test", files{
			"default.nix": "{ imports = [ ./a.nix ]; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"test.nix":    "{ pkgs, ... }: pkgs.testers.runNixOSTest { nodes.one = { lib, ... }: { my.web.port = lib.mkForce 443; }; nodes.two = { my.web.port = 1; }; }",
		}, nil},
		{"a machine of a test", files{
			"a.nix":    "{ my.web.port = 80; }",
			"test.nix": "{ pkgs, ... }: pkgs.testers.runNixOSTest { nodes.one = { lib, ... }: { imports = [ ./a.nix ]; my.web.po|rt = lib.mkForce 443; }; nodes.two = { my.web.port = 1; }; }",
		}, []string{"Also set in:", "- a.nix:1: `80`, plain (100), loses to this line", "", "This line has `mkForce` (50). " + lowestWins}},
		{"home manager", files{
			"default.nix": "{ imports = [ ./a.nix ]; home-manager.users.me = import ./home.nix; home-manager.users.you = { imports = [ ./home.nix ]; }; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"home.nix":    "{ my.web.port = 443; }",
		}, nil},
		{"files that nothing connects", files{
			"a.nix": "{ my.web.po|rt = 80; }",
			"b.nix": "{ my.web.port = 443; }",
		}, nil},
		{"a file that a helper loads", files{
			"default.nix": "{ config, lib, ... }: let cfg = config.x; fragment = file: import file { inherit lib cfg; }; in { config = lib.mkMerge [ (fragment ./a.nix) (import ./b.nix { inherit lib; }) (lib.mkIf true (fragment ./c.nix)) ]; }",
			"a.nix":       "{ cfg, ... }: { my.web.po|rt = 80; }",
			"b.nix":       "{ lib }: { my.web.port = lib.mkForce 443; }",
			"c.nix":       "{ lib, ... }: { my.web.port = lib.mkForce 444; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkForce` (50), wins over this line", "- c.nix:1: `444`, `mkForce` (50), conditional"}},
		{"a file that is loaded into a part", files{
			"default.nix": "{ imports = [ ./a.nix ]; services.x = import ./b.nix; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, nil},
		{"a priority around a file", files{
			"default.nix": "{ lib, ... }: { imports = [ ./a.nix ]; config = lib.mkForce (import ./b.nix); }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, nil},
		{"the priority of a group", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }: { my.web = lib.mkForce { port = 443; }; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkForce` (50), wins over this line"}},
		{"a priority in a priority", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }: { my.web = lib.mkForce { port = lib.mkDefault 443; }; }",
		}, []string{"Also set in:", "- b.nix:1: `443`"}},
		{"priorities at two depths that do not agree", files{
			"default.nix": both,
			"a.nix":       "{ lib, ... }: { my.web = lib.mkDefault { po|rt = 80; }; }",
			"b.nix":       "{ lib, ... }: { my.web.port = lib.mkOptionDefault 443; }",
		}, []string{"Also set in:", "- b.nix:1: `443`, `mkOptionDefault` (1500)", "", "This line has `mkDefault` (1000). " + lowestWins}},
		{"priorities in a merge", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ lib, ... }: { my.web.port = lib.mkMerge [ (lib.mkForce 443) (lib.mkIf true 1) ]; }",
		}, []string{"Also set in:", "- b.nix:1"}},
		{"a value that may have a priority", files{
			"default.nix": "{ imports = [ ./a.nix ./b.nix ./c.nix ./d.nix ./e.nix ]; }",
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ defaults, ... }: { my.web.port = defaults.port; }",
			"c.nix":       "{ lib, ... }: let port = lib.mkForce 1; in { my.web.port = port; }",
			"d.nix":       "{ lib, ... }: { my.web.port = if true then lib.mkForce 1 else 2; }",
			"e.nix":       "{ config, ... }: { my.web.port = config.my.db.port + 1; }",
		}, []string{"Also set in:", "- c.nix:1: `1`, `mkForce` (50), wins over this line", "- b.nix:1", "- d.nix:1", "- e.nix:1: plain (100)"}},
		{"a function with the name of one of lib", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "let mkForce = x: x; in { my.web.port = mkForce 443; }",
		}, []string{"Also set in:", "- b.nix:1"}},
		{"places in one file", files{
			"a.nix": "{ lib, ... }: { config = lib.mkMerge [\n { my.web.po|rt = 80; }\n (lib.mkIf true { my.web.port = lib.mkForce 443; })\n { my.web.port = lib.mkForce 1; } ]; }",
		}, []string{"Also set in:", "- a.nix:3: `443`, `mkForce` (50), conditional", "- a.nix:4: `1`, `mkForce` (50), wins over this line"}},
		{"many places", files{
			"default.nix": "{ imports = [ ./a.nix ./b.nix ./c.nix ./d.nix ./e.nix ./f.nix ./g.nix ./h.nix ]; }",
			"a.nix":       "{ my.web.po|rt = 80; }", "b.nix": "{ my.web.port = 1; }", "c.nix": "{ my.web.port = 1; }", "d.nix": "{ my.web.port = 1; }",
			"e.nix": "{ my.web.port = 1; }", "f.nix": "{ my.web.port = 1; }", "g.nix": "{ my.web.port = 1; }", "h.nix": "{ lib, ... }: { my.web.port = lib.mkForce 1; }",
		}, []string{"Also set in:", "- h.nix:1: `1`, `mkForce` (50), wins over this line", "- b.nix:1: `1`, plain (100)", "- c.nix:1: `1`, plain (100)", "- d.nix:1: `1`, plain (100)", "- e.nix:1: `1`, plain (100)", "- and 2 more"}},
		{"a long value", files{
			"default.nix": both,
			"a.nix":       "{ my.web.po|rt = 80; }",
			"b.nix":       "{ my.web.port = \"" + strings.Repeat("x", 60) + "\"; }",
		}, []string{"Also set in:", "- b.nix:1: plain (100)"}},
		{"a group is no option", files{
			"default.nix": both,
			"a.nix":       "{ my.we|b = { port = 80; }; }",
			"b.nix":       "{ my.web = { name = 443; }; }",
		}, nil},
		{"a declaration", files{
			"default.nix": both,
			"a.nix":       "{ lib, ... }: { options.my.web.po|rt = lib.mkOption { default = 1; }; }",
			"b.nix":       "{ my.web.port = 443; }",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, uri, line, character := usesWorkspace(t, tc.files)
			got := settingsIn(requestHover(t, handler, uri, line, character))
			if want := strings.Join(tc.want, "\n"); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// The files on disk and in the editor change, and the hover must follow.
func TestHoverOtherSettingsFollowsEdits(t *testing.T) {
	handler, root, uri, line, character := usesWorkspace(t, map[string]string{
		"default.nix": "{ imports = [ ./a.nix ./b.nix ]; }",
		"a.nix":       "{ my.web.po|rt = 80; }",
		"b.nix":       "{ my.web.port = 443; }",
	})
	check := func(when, want string) {
		t.Helper()
		if got := settingsIn(requestHover(t, handler, uri, line, character)); got != want {
			t.Errorf("%s: got\n%s\nwant\n%s", when, got, want)
		}
	}
	changed := func(name string) {
		params := mustJSON(t, map[string]any{"changes": []any{map[string]any{"uri": mustURI(t, filepath.Join(root, name)), "type": 2}}})
		if _, err := handler.Handle(context.Background(), lsp.MethodWorkspaceDidChangeWatchedFiles, params); err != nil {
			t.Fatal(err)
		}
		settle(t, handler)
	}
	check("at first", "Also set in:\n- b.nix:1: `443`, plain (100)")
	openDocument(t, handler, mustURI(t, filepath.Join(root, "b.nix")), "{\n my.web.port = 444; }")
	check("not saved", "Also set in:\n- b.nix:2: `444`, plain (100)")
	openDocument(t, handler, mustURI(t, filepath.Join(root, "default.nix")), "{ imports = [ ./a.nix ]; }")
	check("import removed", "")
	for _, name := range []string{"b.nix", "default.nix"} {
		params := mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, filepath.Join(root, name))}})
		if _, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, params); err != nil {
			t.Fatal(err)
		}
	}
	settle(t, handler)
	check("closed", "Also set in:\n- b.nix:1: `443`, plain (100)")
	writeFile(t, filepath.Join(root, "b.nix"), "{\n\n my.web.port = 4450; }")
	changed("b.nix")
	check("written", "Also set in:\n- b.nix:3: `4450`, plain (100)")
	writeFile(t, filepath.Join(root, "default.nix"), "{ imports = [ ./a.nix ]; }")
	changed("default.nix")
	check("import removed on disk", "")
	writeFile(t, filepath.Join(root, "default.nix"), "{ lib, ... }: { imports = [ ./a.nix ./b.nix ]; }")
	changed("default.nix")
	check("import added on disk", "Also set in:\n- b.nix:3: `4450`, plain (100)")
	if err := os.Remove(filepath.Join(root, "b.nix")); err != nil {
		t.Fatal(err)
	}
	changed("b.nix")
	check("deleted", "")
}

// References of an option that no file of the workspace declares list what the hover does.
func TestReferencesOfSettings(t *testing.T) {
	handler, root, uri, line, character := usesWorkspace(t, map[string]string{
		"default.nix": "{ lib, ... }: { imports = [ ./a.nix ./b.nix ./c.nix ]; }",
		"a.nix":       "{ my.web.po|rt = 80; }",
		"b.nix":       "{ my.web.port = 443; }",
		"c.nix":       "{ lib, ... }: lib.optionalAttrs true { my.web.port = 443; }",
		"other.nix":   "{ my.web.port = 443; }",
	})
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentReferences, referenceParamsJSON(t, uri, line, character, false))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(result)
	var places []Location
	if err := json.Unmarshal(data, &places); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range places {
		got = append(got, fmt.Sprintf("%s:%d", strings.TrimPrefix(l.URI, mustURI(t, root)+"/"), l.Range.Start.Line+1))
	}
	if want := "b.nix:1 c.nix:1"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s", got, want)
	}
}
