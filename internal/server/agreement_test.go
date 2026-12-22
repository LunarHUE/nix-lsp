package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// TestNameAgreement names one function in every way Nix has and asks hover,
// definition, completion and signature help about it. A feature that finds the
// function in a way the others do not know has its own idea of where names come
// from. All of them must use scopes.Origin.
func TestNameAgreement(t *testing.T) {
	root := t.TempDir()
	handler := newTestHandler()
	defer handler.Close()
	pinTestNixpkgs(t, handler)
	const own = "{\n  join = a: b: a;\n}"
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "flake.lock"), pinnedLock)
	writeFile(t, filepath.Join(root, "own.nix"), own)
	initWorkspace(t, handler, root)

	type way struct {
		name string
		// src has the name with the cursor ¦ in it. OWN is a set with a function.
		src string
		// empty lists the features that have no answer, and why says for what reason.
		empty, why string
	}
	const (
		notACall = "an inherit does not call the function"
		inString = "completion offers nothing in a string that names an attribute"
	)
	library := []way{
		{"plain", "{ lib }: lib.mk¦If x", "", ""},
		{"with", "{ lib }: with lib; mk¦If x", "", ""},
		{"inherit", "{ lib }: let s = { inherit lib; }; in s.lib.mk¦If x", "", ""},
		{"inherit from", "{ lib }: let inherit (lib) mkIf; in mk¦If x", "", ""},
		{"in an inherit from", "{ lib }: { inherit (lib) mk¦If; }", "signature", notACall},
		{"let alias", "{ lib }: let l = lib; in l.mk¦If x", "", ""},
		{"rec", "{ lib }: rec { l = lib; a = l.mk¦If x; }", "", ""},
		{"argument with default", "{ pkgs, lib ? pkgs.lib }: lib.mk¦If x", "", ""},
		{"flake input", "inputs: inputs.nixpkgs.lib.mk¦If x", "", ""},
		{"inherit from a flake input", "inputs: let inherit (inputs.nixpkgs) lib; in lib.mk¦If x", "", ""},
		{"of pkgs", "{ pkgs }: pkgs.lib.mk¦If x", "", ""},
		{"with pkgs", "{ pkgs }: with pkgs; lib.mk¦If x", "", ""},
		{"nested select", "{ lib }: let a.b = lib; in a.b.mk¦If x", "", ""},
		{"parentheses", "{ lib }: (lib).mk¦If x", "", ""},
		{"quoted", "{ lib }: lib.\"mk¦If\" x", "completion", inString},
		{"quoted in an inherit from", "{ lib }: { inherit (lib) \"mk¦If\"; }", "completion signature", inString + ", and " + notACall},
		{"quoted on the way", "{ lib }: let a.\"b\" = lib; in a.\"b\".mk¦If x", "", ""},
	}
	file := []way{
		{"plain", "let own = OWN; in own.jo¦in x", "", ""},
		{"with", "let own = OWN; in with own; jo¦in x", "", ""},
		{"with inside a with", "let own = OWN; in with own; with { a = 1; }; jo¦in x", "", ""},
		{"inherit", "let own = OWN; s = { inherit own; }; in s.own.jo¦in x", "", ""},
		{"inherit from", "let own = OWN; inherit (own) join; in jo¦in x", "", ""},
		{"in an inherit from", "let own = OWN; in { inherit (own) jo¦in; }", "signature", notACall},
		{"let alias", "let own = OWN; l = own; in l.jo¦in x", "", ""},
		{"rec", "rec { own = OWN; a = own.jo¦in x; }", "", ""},
		{"argument with default", "{ own ? OWN }: own.jo¦in x", "hover definition completion signature", "the caller can pass any other set"},
		{"nested select", "let a.own = OWN; in a.own.jo¦in x", "", ""},
		{"parentheses", "let own = (OWN); in (own).jo¦in x", "", ""},
		{"quoted", "let own = OWN; in own.\"jo¦in\" x", "completion", inString},
		{"quoted in an inherit from", "let own = OWN; in { inherit (own) \"jo¦in\"; }", "completion signature", inString + ", and " + notACall},
		{"import", "let own = import ./own.nix; in own.jo¦in x", "", ""},
		{"import in place", "(import ./own.nix).jo¦in x", "", ""},
		{"import alias", "let own = import ./own.nix; l = own; in l.jo¦in x", "", ""},
		{"in an inherit from an import", "let own = import ./own.nix; in { inherit (own) jo¦in; }", "signature", notACall},
		{"inherit from an import", "let own = import ./own.nix; inherit (own) join; in jo¦in x", "", ""},
		{"with an import", "with import ./own.nix; jo¦in x", "", ""},
	}

	check := func(t *testing.T, ways []way, name, defined, says string) {
		for _, w := range ways {
			t.Run(w.name, func(t *testing.T) {
				source := strings.Replace(strings.Replace(w.src, "OWN", own, 1), "¦", "|", 1)
				before, after, _ := strings.Cut(source, "|")
				writeFile(t, filepath.Join(root, "main.nix"), before+after)
				uri, line, character := openAt(t, handler, root, "main.nix", source)
				answers := map[string]bool{}
				if hover := requestHover(t, handler, uri, line, character); hover != nil {
					answers["hover"] = strings.Contains(hover.Contents.Value, says)
				}
				answers["definition"] = strings.Contains(definingLine(t, handler, uri, line, character), defined)
				answers["completion"] = slices.Contains(listLabels(requestCompletionList(t, handler, uri, line, character)), name)
				call := character + max(0, strings.Index(after, " x")+1)
				result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentSignatureHelp, positionParams(t, uri, line, call))
				if err != nil {
					t.Fatal(err)
				}
				answers["signature"] = result != nil
				var empty []string
				for _, feature := range []string{"hover", "definition", "completion", "signature"} {
					if !answers[feature] {
						empty = append(empty, feature)
					}
				}
				if got := strings.Join(empty, " "); got != w.empty {
					t.Errorf("%s\nno answer from %q, want %q", w.src, got, w.empty)
				}
				if (w.empty == "") != (w.why == "") {
					t.Error("an empty cell needs a reason")
				}
			})
		}
	}
	t.Run("lib", func(t *testing.T) { check(t, library, "mkIf", "mkIf", "lib.mkIf") })
	t.Run("own", func(t *testing.T) { check(t, file, "join", "join = a: b: a;", "a: b: a") })
}

// definingLine returns the line that go to definition ends on when it is asked
// again on every name it leads to. An inherited name leads to its inherit first.
func definingLine(t *testing.T, handler *Handler, uri string, line, character int) string {
	t.Helper()
	text := ""
	for range 4 {
		at := requestDefinition(t, handler, uri, line, character)
		if at == nil {
			break
		}
		start := at.Range.Start
		if at.URI == uri && start.Line == line && start.Character <= character && character <= at.Range.End.Character {
			break
		}
		uri, line, character = at.URI, start.Line, start.Character
		path, err := vfs.URIToPath(uri)
		if err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text = strings.Split(string(content), "\n")[line]
	}
	return text
}
