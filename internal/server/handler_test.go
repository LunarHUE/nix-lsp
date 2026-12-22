package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// TestHandlerDidOpenVersionZeroRoundTrips proves a legitimate version 0 survives
// the didOpen decode, rather than being silently dropped (the
// omitempty hazard the version stamping fixed).
func TestHandlerDidOpenVersionZeroRoundTrips(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	if _, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidOpen, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri, "version": 0, "text": "{ }\n"},
	})); err != nil {
		t.Fatalf("didOpen error = %v", err)
	}

	if v := handler.session.Snapshot().Open[path].Version; v == nil || *v != 0 {
		t.Fatalf("version = %v, want 0", v)
	}
}

// TestHandlerDidChangeStoresVersion confirms didChange carries the LSP document
// version through to the state.
func TestHandlerDidChangeStoresVersion(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "{ }\n")
	if _, err := handler.Handle(context.Background(), "textDocument/didChange", mustJSON(t, map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": 4},
		"contentChanges": []map[string]any{{"text": "{ a = 1; }\n"}},
	})); err != nil {
		t.Fatalf("didChange error = %v", err)
	}
	if v := handler.session.Snapshot().Open[path].Version; v == nil || *v != 4 {
		t.Fatalf("version after didChange = %v, want 4", v)
	}
}

func TestHandlerDidOpenStoresOverlayAndDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	_, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidOpen, mustJSON(t, map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": "nix",
			"version":    1,
			"text":       "{",
		},
	}))
	if err != nil {
		t.Fatalf("didOpen error = %v", err)
	}

	if got := string(handler.session.Snapshot().Open[path].File.Content()); got != "{" {
		t.Fatalf("content = %q, want the buffer", got)
	}
	if got := waitForDiagnostics(t, handler, uri, 1); len(got) != 1 {
		t.Fatalf("diagnostics = %v, want one syntax diagnostic", got)
	}
}

func TestHandlerDidChangeUpdatesOverlayAndDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "{")
	waitForDiagnostics(t, handler, uri, 1)
	_, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri, "version": 2},
		"contentChanges": []map[string]any{
			{"text": "{ ok = true; }"},
		},
	}))
	if err != nil {
		t.Fatalf("didChange error = %v", err)
	}

	if got := string(handler.session.Snapshot().Open[path].File.Content()); got != "{ ok = true; }" {
		t.Fatalf("content = %q, want changed text", got)
	}
	if got := waitForDiagnostics(t, handler, uri, 0); len(got) != 0 {
		t.Fatalf("diagnostics = %v, want none", got)
	}
}

func TestHandlerDidCloseRemovesOverlayAndDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "{")
	waitForDiagnostics(t, handler, uri, 1)
	if _, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})); err != nil {
		t.Fatalf("didClose error = %v", err)
	}

	if len(handler.session.Snapshot().Open) != 0 {
		t.Fatal("the document stayed open after didClose")
	}
	waitForDiagnostics(t, handler, uri, 0)
}

func TestHandlerInitialize(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	result, err := handler.Handle(context.Background(), lsp.MethodInitialize, nil)
	if err != nil {
		t.Fatalf("initialize error = %v", err)
	}
	init, ok := result.(lsp.InitializeResult)
	if !ok {
		t.Fatalf("result type = %T, want lsp.InitializeResult", result)
	}
	if init.Capabilities.TextDocumentSync != 1 {
		t.Fatalf("TextDocumentSync = %d, want 1", init.Capabilities.TextDocumentSync)
	}
}

func TestHandlerInitializeDiscoversWorkspaceInBackground(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{}")
	writeFile(t, filepath.Join(root, "module.nix"), "{}")
	rootURI := mustURI(t, root)

	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, mustJSON(t, map[string]any{
		"rootUri": rootURI,
	})); err != nil {
		t.Fatalf("initialize error = %v", err)
	}

	settle(t, handler)
	state := handler.session.Snapshot().Disk
	if state.Root != root {
		t.Fatalf("workspace root = %q, want %q", state.Root, root)
	}
	if len(state.Files) != 2 {
		t.Fatalf("workspace files = %d, want 2", len(state.Files))
	}
}

func TestHandlerInitializeStoresWorkspaceDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	flake := filepath.Join(root, "flake.nix")
	writeFile(t, flake, "import ./missing.nix")
	rootURI := mustURI(t, root)
	flakeURI := mustURI(t, flake)

	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, mustJSON(t, map[string]any{
		"rootUri": rootURI,
	})); err != nil {
		t.Fatalf("initialize error = %v", err)
	}

	settle(t, handler)

	diagnostics := settled(t, handler, flakeURI)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	if diagnostics[0].Message != "missing import target ./missing.nix" {
		t.Fatalf("message = %q", diagnostics[0].Message)
	}
}

func TestHandlerDidChangeRefreshesStaticDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{}")
	source := filepath.Join(root, "default.nix")
	writeFile(t, source, "{}")
	rootURI := mustURI(t, root)
	sourceURI := mustURI(t, source)

	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, mustJSON(t, map[string]any{
		"rootUri": rootURI,
	})); err != nil {
		t.Fatalf("initialize error = %v", err)
	}
	settle(t, handler)

	openDocument(t, handler, sourceURI, "{}")
	if got := waitForDiagnostics(t, handler, sourceURI, 0); len(got) != 0 {
		t.Fatalf("diagnostics after open = %+v, want none", got)
	}

	_, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": sourceURI, "version": 2},
		"contentChanges": []map[string]any{
			{"text": "import ./missing.nix"},
		},
	}))
	if err != nil {
		t.Fatalf("didChange error = %v", err)
	}

	diagnostics := waitForDiagnostics(t, handler, sourceURI, 1)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(diagnostics))
	}
	if diagnostics[0].Message != "missing import target ./missing.nix" {
		t.Fatalf("message = %q", diagnostics[0].Message)
	}
}

func TestHandlerPublishesDiagnosticsThroughLSP(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 1)}
	handler.SetNotifier(notifier)

	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)
	openDocument(t, handler, uri, "{")

	var params publishDiagnosticsParams
	select {
	case params = <-notifier.messages:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for publishDiagnostics")
	}
	if params.URI != uri {
		t.Fatalf("uri = %q, want %q", params.URI, uri)
	}
	if len(params.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %d, want 1", len(params.Diagnostics))
	}
	if params.Diagnostics[0].Range.Start.Line != 0 || params.Diagnostics[0].Range.Start.Character != 0 {
		t.Fatalf("start = %+v, want 0:0", params.Diagnostics[0].Range.Start)
	}
}

func TestSmokePublishesUnopenedWorkspaceAndDidChangeDiagnostics(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 16)}
	handler.SetNotifier(notifier)

	root := t.TempDir()
	flake := filepath.Join(root, "flake.nix")
	source := filepath.Join(root, "default.nix")
	writeFile(t, flake, "import ./missing.nix")
	writeFile(t, source, "{}")
	rootURI := mustURI(t, root)
	flakeURI := mustURI(t, flake)
	sourceURI := mustURI(t, source)

	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, mustJSON(t, map[string]any{
		"rootUri": rootURI,
	})); err != nil {
		t.Fatalf("initialize error = %v", err)
	}
	settle(t, handler)
	workspacePublish := waitForPublish(t, notifier, flakeURI, 1)
	if workspacePublish.Diagnostics[0].Message != "missing import target ./missing.nix" {
		t.Fatalf("workspace message = %q", workspacePublish.Diagnostics[0].Message)
	}

	openDocument(t, handler, sourceURI, "{}")
	settle(t, handler) // a clean file has nothing to publish
	if _, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": sourceURI, "version": 2},
		"contentChanges": []map[string]any{
			{"text": "import ./other-missing.nix"},
		},
	})); err != nil {
		t.Fatalf("didChange error = %v", err)
	}
	editPublish := waitForPublish(t, notifier, sourceURI, 1)
	if editPublish.Diagnostics[0].Message != "missing import target ./other-missing.nix" {
		t.Fatalf("edit message = %q", editPublish.Diagnostics[0].Message)
	}
}

func TestHandlerPublishesWarningSeverityForUnusedBinding(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 4)}
	handler.SetNotifier(notifier)

	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)
	openDocument(t, handler, uri, "let x = 1; in 2")

	params := waitForPublish(t, notifier, uri, 1)
	if got := params.Diagnostics[0].Severity; got != 2 {
		t.Fatalf("severity = %d, want 2 (warning)", got)
	}
	if params.Diagnostics[0].Message != `unused binding "x"` {
		t.Fatalf("message = %q, want unused binding", params.Diagnostics[0].Message)
	}
}

func TestHandlerPublishesErrorSeverityForSyntaxDiagnostic(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 4)}
	handler.SetNotifier(notifier)

	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)
	openDocument(t, handler, uri, "{")

	params := waitForPublish(t, notifier, uri, 1)
	if got := params.Diagnostics[0].Severity; got != 1 {
		t.Fatalf("severity = %d, want 1 (error)", got)
	}
}

func TestHandlerInitializeAdvertisesFeatureCapabilities(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	result, err := handler.Handle(context.Background(), lsp.MethodInitialize, nil)
	if err != nil {
		t.Fatalf("initialize error = %v", err)
	}
	init, ok := result.(lsp.InitializeResult)
	if !ok {
		t.Fatalf("result type = %T, want lsp.InitializeResult", result)
	}
	caps := init.Capabilities
	if !caps.DocumentSymbolProvider {
		t.Error("DocumentSymbolProvider = false, want true")
	}
	if !caps.DefinitionProvider {
		t.Error("DefinitionProvider = false, want true")
	}
	if !caps.DocumentHighlightProvider {
		t.Error("DocumentHighlightProvider = false, want true")
	}
}

func TestHandlerDocumentSymbolReturnsHierarchy(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	// Line layout (0-based):
	//   0: let
	//   1:   x = 1;
	//   2:   cfg = {
	//   3:     enable = true;
	//   4:     nested = { value = 2; };
	//   5:   };
	//   6: in
	//   7:   cfg
	src := "let\n  x = 1;\n  cfg = {\n    enable = true;\n    nested = { value = 2; };\n  };\nin\n  cfg"
	openDocument(t, handler, uri, src)

	symbols := requestDocumentSymbols(t, handler, uri)
	if len(symbols) != 2 {
		t.Fatalf("top-level symbols = %d (%+v), want 2", len(symbols), symbols)
	}

	x := symbolByName(t, symbols, "x")
	if x.Kind != 13 {
		t.Errorf("x kind = %d, want 13 (Variable)", x.Kind)
	}
	if x.SelectionRange.Start.Line != 1 || x.SelectionRange.Start.Character != 2 {
		t.Errorf("x selectionRange start = %+v, want 1:2", x.SelectionRange.Start)
	}

	cfg := symbolByName(t, symbols, "cfg")
	if cfg.Kind != 13 {
		t.Errorf("cfg kind = %d, want 13 (Variable, let binding)", cfg.Kind)
	}
	if len(cfg.Children) != 2 {
		t.Fatalf("cfg children = %d (%+v), want 2", len(cfg.Children), cfg.Children)
	}

	enable := symbolByName(t, cfg.Children, "enable")
	if enable.Kind != 8 {
		t.Errorf("enable kind = %d, want 8 (Field)", enable.Kind)
	}
	nested := symbolByName(t, cfg.Children, "nested")
	if nested.Kind != 19 {
		t.Errorf("nested kind = %d, want 19 (Object)", nested.Kind)
	}
	value := symbolByName(t, nested.Children, "value")
	if value.Kind != 8 {
		t.Errorf("nested.value kind = %d, want 8 (Field)", value.Kind)
	}
}

func TestHandlerDocumentSymbolAnswersDespiteSyntaxError(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	// Missing closing brace: still parses the let binding.
	openDocument(t, handler, uri, "let\n  x = 1;\nin {\n  a = x;")

	symbols := requestDocumentSymbols(t, handler, uri)
	if symbolByName(t, symbols, "x").Name != "x" {
		t.Fatalf("symbols = %+v, want at least binding x", symbols)
	}
}

func TestHandlerDefinitionOnReferenceReturnsBindingNameRange(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	// 0: let
	// 1:   x = 1;   (x def at 1:2)
	// 2:   y = x;   (x use at 2:6)
	// 3: in
	// 4:   x        (x use at 4:2)
	openDocument(t, handler, uri, "let\n  x = 1;\n  y = x;\nin\n  x")

	location := requestDefinition(t, handler, uri, 2, 6)
	if location == nil {
		t.Fatal("definition on use = null, want binding location")
	}
	if location.URI != uri {
		t.Errorf("location uri = %q, want %q", location.URI, uri)
	}
	if location.Range.Start.Line != 1 || location.Range.Start.Character != 2 {
		t.Errorf("location start = %+v, want 1:2", location.Range.Start)
	}
	if location.Range.End.Character != 3 {
		t.Errorf("location end char = %d, want 3", location.Range.End.Character)
	}
}

func TestHandlerDefinitionOnBindingReturnsOwnRange(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "let\n  x = 1;\n  y = x;\nin\n  x")

	location := requestDefinition(t, handler, uri, 1, 2)
	if location == nil {
		t.Fatal("definition on binding name = null, want own location")
	}
	if location.Range.Start.Line != 1 || location.Range.Start.Character != 2 {
		t.Errorf("location start = %+v, want 1:2", location.Range.Start)
	}
}

func TestHandlerDefinitionOnUnresolvedReturnsNull(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	// 3:   z is unresolved.
	openDocument(t, handler, uri, "let\n  x = 1;\nin\n  z")

	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, positionParams(t, uri, 3, 2))
	if err != nil {
		t.Fatalf("definition error = %v", err)
	}
	if result != nil {
		t.Fatalf("definition on unresolved = %+v, want null", result)
	}
}

func TestHandlerDocumentHighlightOnUseReturnsWriteAndReads(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "let\n  x = 1;\n  y = x;\nin\n  x")

	// Cursor on the final use of x (4:2).
	highlights := requestHighlights(t, handler, uri, 4, 2)
	assertHighlightSet(t, highlights)
}

func TestHandlerDocumentHighlightOnDefinitionReturnsSameSet(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	path := filepath.Join(t.TempDir(), "test.nix")
	uri := mustURI(t, path)

	openDocument(t, handler, uri, "let\n  x = 1;\n  y = x;\nin\n  x")

	// Cursor on the definition of x (1:2).
	highlights := requestHighlights(t, handler, uri, 1, 2)
	assertHighlightSet(t, highlights)
}

func TestHandlerFeatureRequestsOnUnopenedURIAreEmpty(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	// A URI that was never opened and does not exist on disk.
	uri := mustURI(t, filepath.Join(t.TempDir(), "absent.nix"))

	cases := []struct {
		method string
		params json.RawMessage
		want   string
	}{
		{lsp.MethodTextDocumentDocumentSymbol, mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}), "[]"},
		{lsp.MethodTextDocumentDefinition, positionParams(t, uri, 0, 0), "null"},
		{lsp.MethodTextDocumentDocumentHighlight, positionParams(t, uri, 0, 0), "[]"},
	}
	for _, tc := range cases {
		result, err := handler.Handle(context.Background(), tc.method, tc.params)
		if err != nil {
			t.Fatalf("%s error = %v, want nil", tc.method, err)
		}
		if got := string(mustJSON(t, result)); got != tc.want {
			t.Fatalf("%s result = %s, want %s", tc.method, got, tc.want)
		}
	}
}

// assertHighlightSet checks the highlights for the shared `x` fixture: one write
// at the definition (1:2) and two reads at the uses (2:6 and 4:2).
func assertHighlightSet(t *testing.T, highlights []DocumentHighlight) {
	t.Helper()
	if len(highlights) != 3 {
		t.Fatalf("highlights = %d (%+v), want 3", len(highlights), highlights)
	}
	var writes, reads int
	for _, h := range highlights {
		switch h.Kind {
		case 3:
			writes++
			if h.Range.Start.Line != 1 || h.Range.Start.Character != 2 {
				t.Errorf("write highlight start = %+v, want 1:2", h.Range.Start)
			}
		case 2:
			reads++
		default:
			t.Errorf("unexpected highlight kind %d", h.Kind)
		}
	}
	if writes != 1 {
		t.Errorf("write highlights = %d, want 1", writes)
	}
	if reads != 2 {
		t.Errorf("read highlights = %d, want 2", reads)
	}
}

func requestDocumentSymbols(t *testing.T, handler *Handler, uri string) []DocumentSymbol {
	t.Helper()
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDocumentSymbol, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}))
	if err != nil {
		t.Fatalf("documentSymbol error = %v", err)
	}
	symbols, ok := result.([]DocumentSymbol)
	if !ok {
		t.Fatalf("documentSymbol result type = %T, want []DocumentSymbol", result)
	}
	return symbols
}

func requestDefinition(t *testing.T, handler *Handler, uri string, line, character int) *Location {
	t.Helper()
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, positionParams(t, uri, line, character))
	if err != nil {
		t.Fatalf("definition error = %v", err)
	}
	if result == nil {
		return nil
	}
	location, ok := result.(*Location)
	if !ok {
		t.Fatalf("definition result type = %T, want *Location", result)
	}
	return location
}

func requestHighlights(t *testing.T, handler *Handler, uri string, line, character int) []DocumentHighlight {
	t.Helper()
	result, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDocumentHighlight, positionParams(t, uri, line, character))
	if err != nil {
		t.Fatalf("documentHighlight error = %v", err)
	}
	highlights, ok := result.([]DocumentHighlight)
	if !ok {
		t.Fatalf("documentHighlight result type = %T, want []DocumentHighlight", result)
	}
	return highlights
}

func positionParams(t *testing.T, uri string, line, character int) json.RawMessage {
	t.Helper()
	return mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line, "character": character},
	})
}

func symbolByName(t *testing.T, symbols []DocumentSymbol, name string) DocumentSymbol {
	t.Helper()
	for _, symbol := range symbols {
		if symbol.Name == name {
			return symbol
		}
	}
	t.Fatalf("symbol %q not found in %+v", name, symbols)
	return DocumentSymbol{}
}

func openDocument(t *testing.T, handler *Handler, uri string, text string) {
	t.Helper()
	_, err := handler.Handle(context.Background(), lsp.MethodTextDocumentDidOpen, mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri, "text": text},
	}))
	if err != nil {
		t.Fatalf("didOpen error = %v", err)
	}
}

func mustURI(t *testing.T, path string) string {
	t.Helper()
	uri, err := vfs.PathToURI(path)
	if err != nil {
		t.Fatalf("PathToURI error = %v", err)
	}
	return uri
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	return data
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll error = %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}
}
