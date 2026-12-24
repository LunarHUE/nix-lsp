package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// callFixture opens src with the cursor at the mark, beside two package files.
func callFixture(t *testing.T, src string) (*Handler, string, [2]int) {
	t.Helper()
	before, after, ok := strings.Cut(src, "¦")
	if !ok {
		t.Fatalf("no mark in %q", src)
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "pkg.nix"), `{
  lib,
  # Port to listen on.
  port ? 8080,
  host,
}: port
`)
	writeFile(t, filepath.Join(root, "sub", "default.nix"), "import ./deep.nix\n")
	writeFile(t, filepath.Join(root, "sub", "deep.nix"), "/** Adds two numbers. */\na: b: a + b\n")
	handler := NewHandler()
	t.Cleanup(handler.Close)
	path := filepath.Join(root, "main.nix")
	writeFile(t, path, before+after)
	initWorkspace(t, handler, root)
	uri := mustURI(t, path)
	openDocument(t, handler, uri, before+after)
	line := strings.Count(before, "\n")
	column := len([]rune(before[strings.LastIndex(before, "\n")+1:]))
	return handler, uri, [2]int{line, column}
}

// signatureText shows the answer with the current argument in <>.
func signatureText(t *testing.T, src string) (string, SignatureInformation) {
	t.Helper()
	h, uri, at := callFixture(t, src)
	result, err := h.Handle(context.Background(), lsp.MethodTextDocumentSignatureHelp, positionParams(t, uri, at[0], at[1]))
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		return "", SignatureInformation{}
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var help SignatureHelp
	if err := json.Unmarshal(data, &help); err != nil || len(help.Signatures) != 1 {
		t.Fatalf("got %s, %v", data, err)
	}
	s := help.Signatures[0]
	p := s.Parameters[help.ActiveParameter].Label
	return s.Label[:p[0]] + "<" + s.Label[p[0]:p[1]] + ">" + s.Label[p[1]:], s
}

func TestSignatureHelp(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"same file", "let f = a: b: a; in f 1 ¦", "f a <b>"},
		{"imported file", "import ./pkg.nix { port = ¦ }", "import ./pkg.nix { lib, <port ? 8080>, host }"},
		{"two files on", "let add = import ./sub; in add 1 ¦", "add a <b>"},
		{"callPackage", "{ pkgs }: pkgs.callPackage ./pkg.nix { host = ¦; }", "pkgs.callPackage ./pkg.nix { lib, port ? 8080, <host> }"},
		{"builtin", "builtins.foldl' (a: b: a) ¦", "builtins.foldl' op <nul> list"},
		{"lib", "{ lib }: lib.strings.concatStringsSep \",\" ¦", "lib.strings.concatStringsSep sep <list>"},
		{"lib of a flake input", "{ nixpkgs }: let inherit (nixpkgs) lib; in lib.strings.concatStringsSep \",\" ¦", "lib.strings.concatStringsSep sep <list>"},
		{"chain from a flake input", "inputs: let inherit (inputs.nixpkgs) lib; inherit (lib) concatStringsSep; in concatStringsSep \",\" ¦", "concatStringsSep sep <list>"},
		{"lib builtin", "{ lib }: lib.elemAt [ ] ¦", "lib.elemAt xs <n>"},
		{"builder", "{ pkgs }: pkgs.mkShell { packages = [ ¦ ]; }", "pkgs.mkShell { <packages>, ... }"},
		{"own lib", "let lib = { join = 1; }; in lib.join ¦", ""},
		{"unknown", "f 1 ¦", ""},
		{"missing file", "import ./nothing.nix ¦", ""},
		{"no call", "{ a = ¦1; }", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := signatureText(t, tc.src); got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestSignatureHelpDocs(t *testing.T) {
	_, s := signatureText(t, "{ lib }: lib.concatStringsSep \",\" ¦")
	if s.Documentation == nil || !strings.Contains(s.Documentation.Value, "String -> [String] -> String") ||
		!strings.Contains(s.Documentation.Value, "separator") || strings.Contains(s.Documentation.Value, "# Inputs") {
		t.Errorf("got %+v", s.Documentation)
	}
	if d := s.Parameters[0].Documentation; d == nil || d.Value == "" {
		t.Errorf("the first argument has no text: %+v", s.Parameters)
	}
	_, s = signatureText(t, "import ./pkg.nix { port = ¦; }")
	if d := s.Parameters[1].Documentation; d == nil || d.Value != "Port to listen on." {
		t.Errorf("got %+v", s.Parameters)
	}
}

func TestArgumentCompletion(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"required first", "import ./pkg.nix { ¦ }", "lib host port"},
		{"without the given", "import ./pkg.nix { lib = 1; ¦ port = 2; }", "host"},
		{"prefix", "import ./pkg.nix { po¦ }", "port"},
		{"same file", "let f = { a ? 1, b }: a; in f { ¦ }", "b a"},
		{"builder", "{ pkgs }: pkgs.buildGoModule { vendor¦ }", "vendorHash"},
		{"builder function", "{ pkgs }: pkgs.buildGoModule (finalAttrs: { vendor¦ })", "vendorHash"},
		{"lib", "{ lib }: lib.fileset.toSource { ¦ }", "root fileset"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, uri, at := callFixture(t, tc.src)
			list := requestCompletionList(t, h, uri, at[0], at[1])
			if list == nil {
				t.Fatal("got nothing")
			}
			var labels []string
			for _, item := range sortedBySortText(list.Items) {
				labels = append(labels, item.Label)
			}
			if got := strings.Join(labels, " "); got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
			}
		})
	}

	h, uri, at := callFixture(t, "import ./pkg.nix { po¦rt }")
	item := requestCompletionList(t, h, uri, at[0], at[1]).Items[0]
	if item.Detail != "? 8080" || item.Documentation == nil || item.Documentation.Value != "Port to listen on." {
		t.Errorf("got %+v", item)
	}
	if e := item.TextEdit; e.NewText != "port" || e.Range.Start.Character != 19 || e.Range.End.Character != 23 {
		t.Errorf("got the edit %+v", e)
	}

	// Values and sets that no function takes keep the completion they had.
	for _, src := range []string{"import ./pkg.nix { port = ¦; }", "{ ¦ }", "f { ¦ }"} {
		h, uri, at := callFixture(t, src)
		if list := requestCompletionList(t, h, uri, at[0], at[1]); list != nil {
			for _, item := range list.Items {
				if item.Label == "host" || item.Label == "port" {
					t.Errorf("%s: offers %q", src, item.Label)
				}
			}
		}
	}
}

func sortedBySortText(items []CompletionItem) []CompletionItem {
	for i := range items {
		for j := i; j > 0 && items[j].SortText < items[j-1].SortText; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
	return items
}

func TestArgumentHover(t *testing.T) {
	tests := []struct{ src, want string }{
		{"import ./pkg.nix { po¦rt = 1; }", "```nix\nport ? 8080\n```\n\nArgument of `import ./pkg.nix`.\n\nPort to listen on."},
		{"import ./pkg.nix { host¦ = 1; }", "```nix\nhost\n```\n\nRequired argument of `import ./pkg.nix`."},
		{"{ pkgs }: pkgs.callPackage ./pkg.nix { ho¦st = 1; }", "```nix\nhost\n```\n\nArgument of `pkgs.callPackage ./pkg.nix`."},
		{"{ pkgs }: pkgs.mkShell { inputs¦From = [ ]; }", "**inputsFrom** `list of packages`\n\nPackages whose build dependencies to have in the shell.\n\nDefault: `[ ]`\n\n```nix\ninputsFrom = [ self.packages.${system}.default ];\n```"},
	}
	for _, tc := range tests {
		h, uri, at := callFixture(t, tc.src)
		// What the call gives comes after it.
		if got := hoverText(t, h, uri, at); !strings.HasPrefix(got, tc.want+"\n\n---\n\n**") {
			t.Errorf("%s: got %q, want %q first", tc.src, got, tc.want)
		}
	}
	for _, src := range []string{
		"import ./pkg.nix { port.a¦b = 1; }", "import ./pkg.nix { other¦ = 1; }", "import ./pkg.nix { a.port¦ = 1; }", "f { port¦ = 1; }",
	} {
		h, uri, at := callFixture(t, src)
		if got := hoverText(t, h, uri, at); strings.Contains(got, "rgument of") {
			t.Errorf("%s: got %q", src, got)
		}
	}
	h, uri, at := callFixture(t, "let x = import ./pkg.nix {\n  po¦rt = 1;\n}; in x")
	if r := requestHover(t, h, uri, at[0], at[1]).Range; r.Start != (protocolPosition{Line: 1, Character: 2}) || r.End != (protocolPosition{Line: 1, Character: 6}) {
		t.Errorf("got the range %+v", r)
	}
}

func TestLibHover(t *testing.T) {
	tests := []struct {
		src  string
		want []string
	}{
		{"{ lib }: lib.jo¦in \",\" [ ]", []string{"```nix\nlib.join sep list\n```", "String -> [String] -> String", "Concatenates", "**Inputs**"}},
		{"{ lib }: with lib; concatString¦sSep", []string{"lib.concatStringsSep sep list"}},
		{"{ lib }: lib.hea¦d", []string{"lib.head list"}},
		{"{ pkgs }: pkgs.mkSh¦ell { }", []string{"mkShell { ... }", "`inputsFrom`"}},
	}
	for _, tc := range tests {
		h, uri, at := callFixture(t, tc.src)
		got := hoverText(t, h, uri, at)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q is not in %q", tc.src, want, got)
			}
		}
		if strings.Contains(strings.ReplaceAll(got, "\n# =>", ""), "\n# ") {
			t.Errorf("%s: %q has a large heading", tc.src, got)
		}
	}
	for _, src := range []string{"lib.jo¦in", "let lib = { }; in lib.jo¦in", "{ lib }: lib.nothing¦Here", "{ lib ? import ./x.nix }: lib.jo¦in", "{ lib }: l¦ib.join"} {
		h, uri, at := callFixture(t, src)
		if got := hoverText(t, h, uri, at); strings.Contains(got, "lib.join") || strings.Contains(got, "Concatenates") {
			t.Errorf("%s: got %q", src, got)
		}
	}
}

// TestLibFallback uses functions that lib takes from Nix when it has them, so an
// older Nix has them in lib too.
func TestLibFallback(t *testing.T) {
	handler := NewHandler()
	defer handler.Close()
	src := "{ lib }: [ (lib.warn 1 2) (lib.convertHash 1) ]"
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": src}, setting("2.18"))
	openDocument(t, handler, uris["a.nix"], src)
	at := func(name string) [2]int { return [2]int{0, strings.Index(src, name) + 1} }
	if got := hoverText(t, handler, uris["a.nix"], at("warn")); !strings.Contains(got, "lib.warn") || strings.Contains(got, "vailable") || strings.Contains(got, "Needs") {
		t.Errorf("warn: got %q", got)
	}
	if got := hoverText(t, handler, uris["a.nix"], at("convertHash")); !strings.Contains(got, "Not available") {
		t.Errorf("convertHash: got %q", got)
	}
	end := strings.Index(src, " 2)")
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentSignatureHelp, positionParams(t, uris["a.nix"], 0, end+1))
	if err != nil || result == nil {
		t.Errorf("no argument help for lib.warn: %v", err)
	}
}

func TestLibCompletion(t *testing.T) {
	tests := []struct{ name, src, label string }{
		{"empty word", "{ lib }: { a = lib.¦ }", "mkIf"},
		{"next line", "{ lib }: {\n  a = lib.¦\n  b = 1;\n}", "mkIf"},
		{"end of file", "{ lib }: { a = lib.¦", "mkIf"},
		{"list", "{ lib }: [ lib.¦\n foo ]", "mkIf"},
		{"parentheses", "{ lib }: f (lib.mk¦)", "mkIf"},
		{"deeper", "{ lib }: lib.types.¦", "listOf"},
		{"interpolation", "{ lib }: \"${lib.concatS¦}\"", "concatStrings"},
		{"of pkgs", "{ pkgs }: { a = pkgs.lib.mk¦ }", "mkIf"},
		{"flake input", "{ nixpkgs, ... }: { a = nixpkgs.lib.¦ }", "mkIf"},
		{"inherited from a flake input", "{ nixpkgs, ... }: let inherit (nixpkgs) lib; in lib.mk¦", "mkIf"},
		{"inherited twice", "inputs: let inherit (inputs.nixpkgs) lib; inherit (lib) types; in types.li¦", "listOf"},
		{"alias", "{ lib }: let t = lib.types; in t.¦", "listOf"},
		{"inherit", "{ lib }: let inherit (lib) mk¦ in 1", "mkIf"},
		{"own lib", "let lib = { a = 1; }; in lib.¦", ""},
		{"unknown lib", "{ a = lib.¦ }", ""},
		{"no such set", "{ lib }: lib.nothing.¦", ""},
		{"empty source", "{ lib }: { inherit () mk¦; }", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, uri, at := callFixture(t, tc.src)
			list := requestCompletionList(t, h, uri, at[0], at[1])
			if tc.label == "" {
				if list != nil && slices.ContainsFunc(list.Items, func(i CompletionItem) bool { return i.Data != nil && i.Data.Source == "lib" }) {
					t.Errorf("%s: offers names of lib", tc.src)
				}
				return
			}
			if !slices.Contains(listLabels(list), tc.label) {
				t.Fatalf("%s: %q is not in %v", tc.src, tc.label, listLabels(list))
			}
		})
	}

	h, uri, at := callFixture(t, "{ lib }: { inherit (lib) mkIf mk¦; }")
	if slices.Contains(listLabels(requestCompletionList(t, h, uri, at[0], at[1])), "mkIf") {
		t.Error("offers a name that is inherited already")
	}

	h, uri, at = callFixture(t, "{ lib }: { a = lib.strings.concatStringsS¦ }")
	item := itemByLabel(t, requestCompletionList(t, h, uri, at[0], at[1]), "concatStringsSep")
	if item.Documentation != nil || item.Kind != completionItemKindFunction {
		t.Errorf("got %+v", item)
	}
	if e := item.TextEdit; e.NewText != "concatStringsSep" || e.Range.Start.Character != at[1]-14 || e.Range.End.Character != at[1] {
		t.Errorf("got the edit %+v", e)
	}
	if doc := requestResolve(t, h, item).Documentation; doc == nil || !strings.HasPrefix(doc.Value, "```nix\nlib.strings.concatStringsSep sep list\n```") {
		t.Errorf("got %+v", doc)
	}
}

// TestSignatureHelpFiles covers where the called file is read from.
func TestSignatureHelpFiles(t *testing.T) {
	h, uri, at := callFixture(t, "import ./pkg.nix ¦")
	ctx := h.Arrive(context.Background())
	label := func(ctx context.Context) string {
		result, err := h.Handle(ctx, lsp.MethodTextDocumentSignatureHelp, positionParams(t, uri, at[0], at[1]))
		if err != nil {
			t.Fatal(err)
		}
		if help, ok := result.(*SignatureHelp); ok {
			return help.Signatures[0].Label
		}
		return ""
	}
	root := filepath.Dir(mustPath(t, uri))
	openDocument(t, h, mustURI(t, filepath.Join(root, "pkg.nix")), "{ edited }: edited")
	if got := label(context.Background()); got != "import ./pkg.nix { edited }" {
		t.Errorf("open buffer: got %q", got)
	}
	// The buffer opened after this request arrived.
	if got := label(ctx); got != "import ./pkg.nix { lib, port ? 8080, host }" {
		t.Errorf("earlier request: got %q", got)
	}
	// A file that is only in the editor so far.
	openDocument(t, h, mustURI(t, filepath.Join(root, "new.nix")), "{ unsaved }: 1")
	openDocument(t, h, uri, "import ./new.nix ")
	if got := label(context.Background()); got != "import ./new.nix { unsaved }" {
		t.Errorf("unsaved file: got %q", got)
	}
}

func TestSignatureHelpNeverFails(t *testing.T) {
	h := newTestHandler()
	defer h.Close()
	for _, params := range []string{
		`{}`, `[]`, `{"textDocument":{"uri":"untitled:Untitled-1"},"position":{"line":0,"character":0}}`,
		`{"textDocument":{"uri":"file:///nowhere/a.nix"},"position":{"line":9,"character":9}}`,
	} {
		if result, err := h.Handle(context.Background(), lsp.MethodTextDocumentSignatureHelp, json.RawMessage(params)); result != nil || err != nil {
			t.Errorf("%s: got %v, %v", params, result, err)
		}
	}
}

// The documentation of lib.hasAttrByPath has a code block in a list.
func TestSmallHeadingsAfterCodeInList(t *testing.T) {
	const list = "1.  ```nix\n    # code\n    ```\n\n"
	if got, want := smallHeadings(list+"# Inputs"), list+"**Inputs**"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
