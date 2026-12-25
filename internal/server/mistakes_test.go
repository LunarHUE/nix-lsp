package server

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
)

func TestMistakes(t *testing.T) {
	for _, test := range []struct {
		name, source, code, title, result string
		options                           bool
	}{
		{"infinite recursion", "{ config, lib, ... }: { imports = lib.optional config.a.enable ./a.nix; }",
			mistakes.CodeImportsUsesConfig, "", "", false},
		{"overlay", "{ nixpkgs.overlays = [ (final: prev: { hello = final.hello.override { }; }) ]; }",
			mistakes.CodeOverlaySelfReference, "Use", "{ nixpkgs.overlays = [ (final: prev: { hello = prev.hello.override { }; }) ]; }", false},
		{"systemd", "{ systemd.services.a.serviceConfig.ConditionUser = \"a\"; }",
			mistakes.CodeSystemdWrongSection, "Move", "{ systemd.services.a.unitConfig.ConditionUser = \"a\"; }", false},
		{"systemd name", "{ systemd.services.a.serviceConfig.ProtectKernelTunable = true; }",
			mistakes.CodeUnknownSystemdSetting, "Change to 'ProtectKernelTunables'",
			"{ systemd.services.a.serviceConfig.ProtectKernelTunables = true; }", false},
		{"mixed module", "{ config, lib, ... }: { networking.firewall.enable = true; config = { }; }",
			mistakes.CodeMixedModule, "Move", "{ config, lib, ... }: { config.networking.firewall.enable = true; config = { }; }", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := newTestHandler()
			defer handler.Close()
			dir := t.TempDir()
			data := ""
			if test.options {
				data = optionsFixturePath(t)
			}
			initWithDatasets(t, handler, dir, data, "")
			uri := mustURI(t, filepath.Join(dir, "a.nix"))
			openDocument(t, handler, uri, test.source)
			d := waitForDiagnosticCode(t, handler, uri, test.code)

			var fix *CodeAction
			for _, action := range requestCodeActions(t, handler, uri, d.Range.Start.Line, d.Range.Start.Character,
				d.Range.End.Line, d.Range.End.Character, nil) {
				if len(action.Diagnostics) == 1 && action.Diagnostics[0].Code == test.code {
					fix = &action
				}
			}
			if test.result == "" {
				if fix != nil {
					t.Errorf("unexpected fix %q", fix.Title)
				}
				return
			}
			if fix == nil || !strings.HasPrefix(fix.Title, test.title) {
				t.Fatalf("fix = %+v", fix)
			}
			if got := applyEdits(t, test.source, editsFor(t, *fix, uri)); got != test.result {
				t.Errorf("result = %q, want %q", got, test.result)
			}
		})
	}
}

func TestStateVersionHover(t *testing.T) {
	for _, data := range []string{"", optionsFixturePath(t)} {
		handler := newTestHandler()
		defer handler.Close()
		dir := t.TempDir()
		initWithDatasets(t, handler, dir, data, "")
		uri := mustURI(t, filepath.Join(dir, "a.nix"))
		openDocument(t, handler, uri, "{ home.stateVersion = \"25.11\"; }")
		hover := requestHover(t, handler, uri, 0, 8)
		if hover == nil || !strings.Contains(hover.Contents.Value, "Leave it unchanged") {
			t.Errorf("options %q: hover = %+v", data, hover)
		}
	}
}
