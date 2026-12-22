package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// awkwardModule opens src as a module against datasets whose names and values
// cannot be written without quotes or escapes.
func awkwardModule(t *testing.T, handler *Handler, src string) string {
	t.Helper()
	option := func(typ string, loc ...string) map[string]any {
		return map[string]any{"loc": loc, "type": typ, "declarations": []string{}, "description": "d", "readOnly": false}
	}
	optionsJSON, err := json.Marshal(map[string]any{
		"sysctl.net.core.rmem_max": option("boolean", "sysctl", "net.core.rmem_max"),
		"sysctl.4ti2":              option("boolean", "sysctl", "4ti2"),
		"sysctl.with":              option("boolean", "sysctl", "with"),
		"sysctl.plain":             option("boolean", "sysctl", "plain"),
		"mode":                     option(`one of "a${b}", "no"`, "svc", "mode"),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	optionsPath, packagesPath := filepath.Join(dir, "options.json"), filepath.Join(dir, "packages.json")
	writeFile(t, optionsPath, string(optionsJSON))
	writeFile(t, packagesPath, `{"version": 2, "packages": {`+
		`"4ti2": {"name": "4ti2-1", "pname": "4ti2", "version": "1", "meta": {}},`+
		`"4ti3x": {"name": "4ti3x-1", "pname": "4ti3x", "version": "1", "meta": {}},`+
		`"with": {"name": "with-1", "pname": "with", "version": "1", "meta": {}},`+
		`"wit-ok": {"name": "wit-ok-1", "pname": "wit-ok", "version": "1", "meta": {}}}}`)

	root := t.TempDir()
	path := filepath.Join(root, "mod.nix")
	writeFile(t, path, src)
	initWithDatasets(t, handler, root, optionsPath, packagesPath)
	uri := mustURI(t, path)
	openDocument(t, handler, uri, src)
	return uri
}

// atBar removes the `|` from marked and returns the rest with its position.
func atBar(t *testing.T, marked string) (string, int, int) {
	t.Helper()
	line, character := posOf(t, marked, "|", 0)
	return strings.Replace(marked, "|", "", 1), line, character
}

func applyCompletion(t *testing.T, src string, item CompletionItem) string {
	t.Helper()
	if item.TextEdit == nil {
		t.Fatalf("item %q has no textEdit", item.Label)
	}
	return applyEdits(t, src, []TextEdit{{Range: item.TextEdit.Range, NewText: item.TextEdit.NewText}})
}

func TestInsertedNamesQuoted(t *testing.T) {
	for _, tc := range []struct{ marked, label, want string }{
		{`{ sysctl.| = true; }`, "net.core.rmem_max", `{ sysctl."net.core.rmem_max" = true; }`},
		{`{ sysctl.| = true; }`, "4ti2", `{ sysctl."4ti2" = true; }`},
		{`{ sysctl.wi| = true; }`, "with", `{ sysctl."with" = true; }`},
		{`{ sysctl.pl| = true; }`, "plain", `{ sysctl.plain = true; }`},
		{`{ x = pkgs.|; }`, "4ti2", `{ x = pkgs."4ti2"; }`},
		{`{ x = pkgs.wit|; }`, "with", `{ x = pkgs."with"; }`},
	} {
		handler := newTestHandler()
		src, line, character := atBar(t, tc.marked)
		uri := awkwardModule(t, handler, src)
		list := requestCompletionList(t, handler, uri, line, character)
		got := applyCompletion(t, src, itemByLabel(t, list, tc.label))
		if got != tc.want {
			t.Errorf("%s + %s = %s, want %s", tc.marked, tc.label, got, tc.want)
		}
		if tree, err := syntax.Parse([]byte(got)); err != nil || tree.Root().HasError() {
			t.Errorf("%s does not parse", got)
		}
		handler.Close()
	}

	// A bare name cannot be quoted, so it is not offered.
	handler := newTestHandler()
	defer handler.Close()
	src, line, character := atBar(t, `{ x = with pkgs; [ wit| ]; }`)
	uri := awkwardModule(t, handler, src)
	if got := strings.Join(listLabels(requestCompletionList(t, handler, uri, line, character)), " "); got != "wit-ok" {
		t.Errorf("bare names = %q, want only wit-ok", got)
	}
}

func TestDidYouMeanQuoted(t *testing.T) {
	for _, tc := range []struct{ src, code, title, want string }{
		{`{ config, ... }: { sysctl."net.core.rmem_mx" = true; }`, datadiag.CodeUnknownOption,
			`Change to '"net.core.rmem_max"'`, `{ config, ... }: { sysctl."net.core.rmem_max" = true; }`},
		{`{ x = pkgs."4ti3"; }`, datadiag.CodeUnknownPackage,
			`Change to '"4ti2"'`, `{ x = pkgs."4ti2"; }`},
	} {
		handler := newTestHandler()
		uri := awkwardModule(t, handler, tc.src)
		d := waitForDiagnosticCode(t, handler, uri, tc.code)
		actions := requestCodeActions(t, handler, uri,
			d.Range.Start.Line, d.Range.Start.Character, d.Range.End.Line, d.Range.End.Character, nil)
		if got := applyEdits(t, tc.src, actionByTitle(t, actions, tc.title).Edit.Changes[uri]); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
		handler.Close()
	}
}

func TestEnumValueEscaped(t *testing.T) {
	t.Run("completion", func(t *testing.T) {
		handler := newTestHandler()
		defer handler.Close()
		src, line, character := atBar(t, `{ svc.mode = "a|"; }`)
		uri := awkwardModule(t, handler, src)
		got := applyCompletion(t, src, itemByLabel(t, requestCompletionList(t, handler, uri, line, character), "a${b}"))
		if want := `{ svc.mode = "a\${b}"; }`; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
	t.Run("quick fix", func(t *testing.T) {
		handler := newTestHandler()
		defer handler.Close()
		src := `{ config, ... }: { svc.mode = "a{b}"; }`
		uri := awkwardModule(t, handler, src)
		d := waitForDiagnosticCode(t, handler, uri, datadiag.CodeOptionTypeMismatch)
		actions := requestCodeActions(t, handler, uri,
			d.Range.Start.Line, d.Range.Start.Character, d.Range.End.Line, d.Range.End.Character, nil)
		got := applyEdits(t, src, actionByTitle(t, actions, `Change to '"a\${b}"'`).Edit.Changes[uri])
		if want := `{ config, ... }: { svc.mode = "a\${b}"; }`; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
}

const followsHead = "{\n  inputs.nixpkgs.url = \"u1\";\n  inputs.hm.url = \"u2\";\n  inputs.nix-darwin.url = \"u3\";\n"

func followsItemsAt(t *testing.T, marked string) (string, []CompletionItem) {
	t.Helper()
	handler := newTestHandler()
	t.Cleanup(func() { handler.Close() })
	src, line, character := atBar(t, marked)
	uri := completionWorkspace(t, handler, src)
	return src, requestCompletion(t, handler, uri, line, character)
}

func TestFollowsCompletionAfterSlash(t *testing.T) {
	tail := "\n  outputs = { self, nixpkgs, hm }: { };\n}\n"
	// The segment after the slash names an input of hm, which nixls cannot list.
	if _, items := followsItemsAt(t, followsHead+`  inputs.hm.inputs.nixpkgs.follows = "nix-darwin/|";`+tail); items != nil {
		t.Errorf("after a slash: got %v, want nothing", labelsOf(items))
	}
	src, items := followsItemsAt(t, followsHead+`  inputs.hm.inputs.nixpkgs.follows = "nix|foo";`+tail)
	if got := strings.Join(labelsOf(items), " "); got != "nix-darwin nixpkgs" {
		t.Fatalf("labels = %q", got)
	}
	if got, want := applyCompletion(t, src, items[0]), strings.Replace(src, "nixfoo", "nix-darwin", 1); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestFollowsCompletionWithoutSemicolon(t *testing.T) {
	for _, line := range []string{
		`  inputs.hm.inputs.nixpkgs.follows = "ni|"`,
		`  inputs.hm.inputs.nixpkgs.follows = "ni|`,
	} {
		src, items := followsItemsAt(t, followsHead+line+"\n  outputs = { self, nixpkgs, hm }: { };\n}\n")
		if got := strings.Join(labelsOf(items), " "); got != "nix-darwin nixpkgs" {
			t.Fatalf("%s: labels = %q", line, got)
		}
		if got, want := applyCompletion(t, src, items[1]), strings.Replace(src, `"ni`, `"nixpkgs`, 1); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestFormalCompletionReplacesWord(t *testing.T) {
	src, items := followsItemsAt(t, followsHead+"  outputs = { self, h|x }: { };\n}\n")
	if len(items) == 0 || items[0].Label != "hm" {
		t.Fatalf("items = %v, want hm first", labelsOf(items))
	}
	if got, want := applyCompletion(t, src, items[0]), strings.Replace(src, "hx", "hm", 1); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// A default value is not a formal name.
	if _, items := followsItemsAt(t, followsHead+"  outputs = { self, x ? h| }: { };\n}\n"); items != nil {
		t.Errorf("in a default: got %v, want nothing", labelsOf(items))
	}
}
