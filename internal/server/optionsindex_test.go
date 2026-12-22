package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// optionsFixturePath returns the absolute path to the shared decompressed
// options.json fixture (21 entries) used to load an index without networking.
func optionsFixturePath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "analysis", "options", "testdata", "options.fixture.json"))
	if err != nil {
		t.Fatalf("Abs error = %v", err)
	}
	return path
}

// initWithOptions initializes handler with rootUri and an explicit optionsPath,
// then waits for workspace discovery. The explicit-path load is synchronous, so
// the index is published by the time initialize returns.
func initWithOptions(t *testing.T, handler *Handler, root, optionsPath string) {
	t.Helper()
	params := map[string]any{"rootUri": mustURI(t, root)}
	if optionsPath != "" {
		params["initializationOptions"] = map[string]any{"optionsPath": optionsPath}
	}
	if _, err := handler.Handle(context.Background(), "initialize", mustJSON(t, params)); err != nil {
		t.Fatalf("initialize error = %v", err)
	}
	settle(t, handler)
}

func TestOptionsLoadFromFixture(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	initWithOptions(t, handler, t.TempDir(), optionsFixturePath(t))

	data := handler.options.Snapshot()
	if data == nil {
		t.Fatal("options snapshot = nil, want loaded index")
	}
	if got := data.Index.Len(); got != 21 {
		t.Errorf("index.Len() = %d, want 21", got)
	}
}

func TestOptionsPathOffStaysNil(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	initWithOptions(t, handler, t.TempDir(), "off")

	if data := handler.options.Snapshot(); data != nil {
		t.Errorf("options snapshot = %v, want nil for optionsPath \"off\"", data)
	}
}

func TestOptionsPathMissingFileStaysNil(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	missing := filepath.Join(t.TempDir(), "does-not-exist.json")
	initWithOptions(t, handler, t.TempDir(), missing)

	if data := handler.options.Snapshot(); data != nil {
		t.Errorf("options snapshot = %v, want nil for a missing file", data)
	}
}

// modFixture is a NixOS module snippet: a nested option binding plus a value list
// so the hover tests can target both an option segment and a plain value.
const modFixture = "{ pkgs, ... }: { networking.firewall.allowedTCPPorts = [ 22 ]; }"

func TestHandlerHoverOptionDoc(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, modFixture)
	initWithOptions(t, handler, root, optionsFixturePath(t))
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, modFixture)

	line, char := posOf(t, modFixture, "allowedTCPPorts", 0)
	hover := requestHover(t, handler, modURI, line, char+1)
	if hover == nil {
		t.Fatal("hover = null, want option-doc hover")
	}
	value := hover.Contents.Value
	for _, want := range []string{
		"**networking.firewall.allowedTCPPorts**",
		"List of TCP ports",
	} {
		if !strings.Contains(value, want) {
			t.Errorf("hover value missing %q:\n%s", want, value)
		}
	}
	if hover.Contents.Kind != "markdown" {
		t.Errorf("kind = %q, want markdown", hover.Contents.Kind)
	}
	// The range spans exactly the hovered segment.
	if hover.Range.Start.Line != line || hover.Range.Start.Character != char {
		t.Errorf("range start = %d:%d, want %d:%d", hover.Range.Start.Line, hover.Range.Start.Character, line, char)
	}
	wantEnd := char + len("allowedTCPPorts")
	if hover.Range.End.Line != line || hover.Range.End.Character != wantEnd {
		t.Errorf("range end = %d:%d, want %d:%d", hover.Range.End.Line, hover.Range.End.Character, line, wantEnd)
	}
}

// TestHandlerHoverOptionFixtureNoLink is the negative counterpart: a fixture-mode
// (explicit-path) load records no channel, so the "Declared in" line stays and no
// GitHub link is emitted.
func TestHandlerHoverOptionFixtureNoLink(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, modFixture)
	initWithOptions(t, handler, root, optionsFixturePath(t))
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, modFixture)

	line, char := posOf(t, modFixture, "allowedTCPPorts", 0)
	hover := requestHover(t, handler, modURI, line, char+1)
	if hover == nil {
		t.Fatal("hover = null, want option-doc hover")
	}
	value := hover.Contents.Value
	if !strings.Contains(value, "Declared in") {
		t.Errorf("hover value missing \"Declared in\":\n%s", value)
	}
	if strings.Contains(value, "github.com") {
		t.Errorf("fixture-mode hover carries a github.com link (channel should be empty):\n%s", value)
	}
}

func TestHandlerHoverOptionOffReturnsNull(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, modFixture)
	initWithOptions(t, handler, root, "off")
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, modFixture)

	line, char := posOf(t, modFixture, "allowedTCPPorts", 0)
	if hover := requestHover(t, handler, modURI, line, char+1); hover != nil {
		t.Fatalf("hover with optionsPath \"off\" = %+v, want null", hover)
	}
}

func TestHandlerHoverOptionOnValueReturnsNull(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, modFixture)
	initWithOptions(t, handler, root, optionsFixturePath(t))
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, modFixture)

	// The `22` inside the value list is not an option path.
	line, char := posOf(t, modFixture, "22", 0)
	if hover := requestHover(t, handler, modURI, line, char); hover != nil {
		t.Fatalf("hover on value = %+v, want null", hover)
	}
}

func TestHandlerHoverOptionInstanceSegmentFallsBackToPrefix(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	const mod = "{ config, ... }: { systemd.services.demo-web.serviceConfig = {}; }"
	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, mod)
	initWithOptions(t, handler, root, optionsFixturePath(t))
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, mod)

	// `demo-web` names a wildcard instance: no doc at the <name> node, so the
	// hover falls back to the systemd.services attrsOf doc and says so honestly.
	line, char := posOf(t, mod, "demo-web", 0)
	hover := requestHover(t, handler, modURI, line, char+1)
	if hover == nil {
		t.Fatal("hover on instance segment = null, want attrsOf prefix hover")
	}
	value := hover.Contents.Value
	if !strings.Contains(value, "**systemd.services**") {
		t.Errorf("hover header does not name the matched prefix:\n%s", value)
	}
	if !strings.Contains(value, "service units") {
		t.Errorf("hover value missing the systemd.services description:\n%s", value)
	}
}

func TestHandlerHoverOptionWildcardHeaderUsesInstanceName(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	const mod = "{ config, ... }: { systemd.services.demo-web = { description = \"demo\"; }; }"
	root := t.TempDir()
	modPath := filepath.Join(root, "mod.nix")
	writeFile(t, modPath, mod)
	initWithOptions(t, handler, root, optionsFixturePath(t))
	modURI := mustURI(t, modPath)
	openDocument(t, handler, modURI, mod)

	// `description` resolves through the <name> wildcard; the header must carry
	// the user's own instance name, never a stripped-placeholder "..".
	line, char := posOf(t, mod, "description", 0)
	hover := requestHover(t, handler, modURI, line, char+1)
	if hover == nil {
		t.Fatal("hover on wildcard-resolved option = null, want doc hover")
	}
	value := hover.Contents.Value
	if !strings.Contains(value, "**systemd.services.demo-web.description**") {
		t.Errorf("hover header does not name the concrete instance:\n%s", value)
	}
	if strings.Contains(value, "..") {
		t.Errorf("hover header carries a stripped-placeholder \"..\":\n%s", value)
	}
}

// The lib output of a flake is no option, though NixOS has one with that name.
func TestHandlerHoverFlakeLibIsNoOption(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	root := t.TempDir()
	optionsPath := filepath.Join(root, "options.json")
	writeFile(t, optionsPath, `{"lib": {"type": "attribute set", "description": "Helper functions for modules.", "loc": ["lib"], "declarations": []}}`)
	for name, want := range map[string]bool{"flake.nix": false, "module.nix": true} {
		text := "{ outputs = { self }: { lib.x = 1; }; }"
		if want {
			text = "{ config, ... }: { lib.x = 1; }"
		}
		path := filepath.Join(root, name)
		writeFile(t, path, text)
		initWithOptions(t, handler, root, optionsPath)
		uri := mustURI(t, path)
		openDocument(t, handler, uri, text)
		line, char := posOf(t, text, "lib", 0)
		hover := requestHover(t, handler, uri, line, char)
		if got := hover != nil && strings.Contains(hover.Contents.Value, "Helper functions"); got != want {
			t.Errorf("hover on lib in %s has the option: %v, want %v", name, got, want)
		}
	}
}
