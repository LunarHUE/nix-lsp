package server

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// These tests drive a whole Handler through the messages a client sends. They run
// in synctest bubbles, which fail if a goroutine outlives Close.

// wire is a client that checks the JSON of everything it gets.
type wire struct {
	recorder
	t      *testing.T
	closed bool
}

func (w *wire) Notify(ctx context.Context, method string, params any) error {
	data, err := json.Marshal(params)
	if err != nil || strings.Contains(string(data), `"diagnostics":null`) {
		w.t.Errorf("bad %s params %s: %v", method, data, err)
	}
	w.mu.Lock()
	if w.closed {
		w.t.Errorf("%s after Close", method)
	}
	w.mu.Unlock()
	return w.recorder.Notify(ctx, method, params)
}

// withHandler runs f with a handler and its client in a bubble.
func withHandler(t *testing.T, f func(t *testing.T, h *Handler, w *wire)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h, w := NewHandler(), &wire{t: t}
		h.SetNotifier(w)
		f(t, h, w)
		h.Close()
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
		synctest.Wait()
	})
}

// quiet lets every debounce end and all work finish.
func quiet() {
	synctest.Wait()
	time.Sleep(time.Second) // the bubble's fake clock
	synctest.Wait()
}

func send(t *testing.T, h *Handler, method string, params any) {
	t.Helper()
	if _, err := h.Handle(context.Background(), method, mustJSON(t, params)); err != nil {
		t.Fatalf("%s error = %v", method, err)
	}
}

// changeText sends a didChange. version may be nil.
func changeText(t *testing.T, h *Handler, uri string, version any, changes ...map[string]any) {
	t.Helper()
	send(t, h, lsp.MethodTextDocumentDidChange, map[string]any{
		"textDocument": map[string]any{"uri": uri, "version": version}, "contentChanges": changes,
	})
}

func whole(text string) map[string]any { return map[string]any{"text": text} }

func ranged(line, char, endLine, endChar int, text string) map[string]any {
	return map[string]any{"text": text, "range": map[string]any{
		"start": map[string]int{"line": line, "character": char},
		"end":   map[string]int{"line": endLine, "character": endChar},
	}}
}

func (w *wire) want(t *testing.T, uri string, count int) {
	t.Helper()
	if got, _ := w.at(uri); len(got) != count {
		t.Errorf("%s shows %d diagnostics, want %d: %+v", filepath.Base(uri), len(got), count, got)
	}
}

func TestNoFileIsDropped(t *testing.T) {
	const files = 300
	dir := t.TempDir()
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		uris := make([]string, files)
		for i := range uris {
			uris[i] = mustURI(t, filepath.Join(dir, fmt.Sprintf("%d.nix", i)))
			openDocument(t, h, uris[i], brokenNix)
		}
		quiet()
		for _, uri := range uris {
			w.want(t, uri, 1)
		}
		for i, uri := range uris {
			changeText(t, h, uri, i, whole("{ }"))
		}
		quiet()
		for _, uri := range uris {
			w.want(t, uri, 0)
		}
	})
}

// Closing a buffer shows the file on disk again. Only a file outside the
// workspace has nothing left to show.
func TestCloseShowsTheDisk(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "a.nix"), brokenNix)
	writeFile(t, filepath.Join(outside, "b.nix"), brokenNix)
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		initWorkspace(t, h, root)
		in, out := mustURI(t, filepath.Join(root, "a.nix")), mustURI(t, filepath.Join(outside, "b.nix"))
		openDocument(t, h, in, "{ }")
		openDocument(t, h, out, brokenNix)
		quiet()
		w.want(t, in, 0)
		w.want(t, out, 1)
		for _, uri := range []string{in, out} {
			send(t, h, lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": uri}})
		}
		quiet()
		w.want(t, in, 1)
		w.want(t, out, 0)
	})
}

// Edits, watched files and a dataset land in every order. The client must end up
// with the diagnostics of the last text and the loaded dataset.
func TestLastTextWins(t *testing.T) {
	const unknown = "{ config, ... }:\n{ networking.firewal.enable = true; }\n"
	fixture := optionsFixturePath(t)
	for name, order := range map[string]string{
		"dataset first": "dataset edit watch", "dataset last": "edit watch dataset", "edit last": "watch dataset edit",
		"burst": "edit dataset break watch edit break edit",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "a.nix")
			writeFile(t, path, brokenNix)
			for i := range 40 {
				writeFile(t, filepath.Join(root, fmt.Sprintf("other%d.nix", i)), brokenNix)
			}
			withHandler(t, func(t *testing.T, h *Handler, w *wire) {
				initWorkspace(t, h, root)
				uri := mustURI(t, path)
				openDocument(t, h, uri, brokenNix)
				for version, step := range strings.Fields(order) {
					switch step {
					case "edit":
						changeText(t, h, uri, version, whole(unknown))
					case "break":
						changeText(t, h, uri, version, whole(brokenNix))
					case "dataset":
						h.options.WantFile(fixture)
					case "watch":
						sendWatchedFiles(t, h, []map[string]any{{"uri": uri, "type": 2}})
					}
				}
				quiet()
				if got, _ := w.at(uri); len(got) != 1 || !strings.HasPrefix(got[0].Message, "unknown option") {
					t.Errorf("shows %+v, want the unknown option", got)
				}
			})
		})
	}
}

// Packages load only when a file needs them, and every file that did is then
// computed again, open or closed.
func TestPackagesArriveForFilesThatNeedThem(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.nix"), "{ }")
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	const user = "{ pkgs, ... }: { x = pkgs.htoop; }"
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		initWithDatasets(t, h, root, "off", packagesFixturePath(t))
		quiet()
		if h.packages.Loaded() != nil {
			t.Error("packages loaded for a workspace that uses none")
		}
		closed := filepath.Join(root, "b.nix")
		writeFile(t, closed, user)
		sendWatchedFiles(t, h, []map[string]any{{"uri": mustURI(t, closed), "type": 1}})
		openDocument(t, h, mustURI(t, filepath.Join(root, "c.nix")), user)
		quiet()
		w.want(t, mustURI(t, closed), 1)
		w.want(t, mustURI(t, filepath.Join(root, "c.nix")), 1)
	})
}

func TestCloseDuringWork(t *testing.T) {
	root := t.TempDir()
	for i := range 100 {
		writeFile(t, filepath.Join(root, fmt.Sprintf("%d.nix", i)), brokenNix)
	}
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		send(t, h, lsp.MethodInitialize, map[string]any{"rootUri": mustURI(t, root)})
		openDocument(t, h, mustURI(t, filepath.Join(root, "0.nix")), brokenNix)
		h.options.WantFile(optionsFixturePath(t))
	})
	withHandler(t, func(*testing.T, *Handler, *wire) {}) // never initialized
}

// A workspace that cannot be read ends the progress and leaves buffers working.
func TestUnreadableWorkspace(t *testing.T) {
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		n := &progressNotifier{}
		h.SetNotifier(n)
		h.SetCaller(&captureCaller{})
		send(t, h, lsp.MethodInitialize, map[string]any{
			"rootUri":      mustURI(t, filepath.Join(t.TempDir(), "gone")),
			"capabilities": map[string]any{"window": map[string]any{"workDoneProgress": true}},
		})
		uri := mustURI(t, "/tmp/a.nix")
		openDocument(t, h, uri, brokenNix)
		quiet()
		if got, _ := n.at(uri); len(got) != 1 {
			t.Errorf("the buffer shows %+v, want 1 error", got)
		}
		if events := n.snapshot(); len(events) < 2 || events[len(events)-1].value["kind"] != "end" {
			t.Errorf("progress = %+v, want an end", events)
		}
	})
}

// The server hands Handle the context that Arrive returned, however late the
// request runs.
func TestRequestSeesTheStateAtArrival(t *testing.T) {
	withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
		uri := mustURI(t, "/tmp/a.nix")
		openDocument(t, h, uri, "{ before = 1; }")
		ctx := h.Arrive(context.Background())
		changeText(t, h, uri, 2, whole("{ after = 1; }"))
		result, err := h.Handle(ctx, lsp.MethodTextDocumentDocumentSymbol, mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}}))
		if err != nil {
			t.Fatal(err)
		}
		if got := result.([]DocumentSymbol); len(got) != 1 || got[0].Name != "before" {
			t.Errorf("symbols = %+v, want the ones at arrival", got)
		}
	})
}

// Every request about a document answers from the text it arrived with, also when
// that text has changed by the time it runs.
func TestDocumentRequestsSeeTheTextAtArrival(t *testing.T) {
	const before = `{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs";
  outputs = { self, nixpkgs }: let unused = 1; path = ./flake.nix; in {
    systemd.services.a.serviceConfig.ConditionUser = path;
  };
}
`
	const lock = `{"nodes":{"root":{"inputs":{"nixpkgs":"nixpkgs"}},"nixpkgs":{"locked":{"rev":"1a2b3c4d5e","lastModified":1}}},"root":"root","version":7}`
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), before)
	writeFile(t, filepath.Join(root, "flake.lock"), lock)
	withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
		initWorkspace(t, h, root)
		uri := mustURI(t, filepath.Join(root, "flake.nix"))
		openDocument(t, h, uri, before)
		quiet()
		at := map[string]any{"line": 2, "character": 47}
		params := mustJSON(t, map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"position":     at,
			"positions":    []any{at},
			"newName":      "renamed",
			"context":      map[string]any{"diagnostics": []any{}, "includeDeclaration": true},
			"range":        map[string]any{"start": map[string]any{"line": 0, "character": 0}, "end": map[string]any{"line": 6, "character": 0}},
		})
		ask := func(ctx context.Context, method string) string {
			t.Helper()
			result, err := h.Handle(ctx, method, params)
			if err != nil {
				return err.Error()
			}
			return string(mustJSON(t, result))
		}
		methods := map[string]string{
			lsp.MethodTextDocumentDocumentSymbol: "inputs.nixpkgs.url",
			lsp.MethodTextDocumentReferences:     "range",
			lsp.MethodTextDocumentDocumentLink:   "flake.nix",
			lsp.MethodTextDocumentPrepareRename:  "path",
			lsp.MethodTextDocumentRename:         "renamed",
			lsp.MethodTextDocumentSelectionRange: "parent",
			lsp.MethodTextDocumentCodeLens:       "1a2b3c4",
			lsp.MethodTextDocumentInlayHint:      "1a2b3c4",
			lsp.MethodTextDocumentCodeAction:     "unitConfig",
		}
		ctx := h.Arrive(context.Background())
		want := map[string]string{}
		for method, part := range methods {
			want[method] = ask(ctx, method)
			if !strings.Contains(want[method], part) {
				t.Errorf("%s = %s, want %q in it", method, want[method], part)
			}
		}
		changeText(t, h, uri, 2, whole("\n\n\n{ }"))
		quiet()
		for method := range methods {
			if got := ask(ctx, method); got != want[method] {
				t.Errorf("%s after the change = %s, want the answer at arrival, %s", method, got, want[method])
			}
			if got := ask(context.Background(), method); got == want[method] {
				t.Errorf("%s asked after the change still answers from the old text", method)
			}
		}
	})
}

func TestChanges(t *testing.T) {
	const text = "{\n  a = 1;\n  b = 2;\n}\n"
	for name, tc := range map[string]struct {
		changes []map[string]any
		want    string
	}{
		"whole":              {[]map[string]any{whole("{ }")}, "{ }"},
		"last whole wins":    {[]map[string]any{whole("{"), whole("{ }")}, "{ }"},
		"range":              {[]map[string]any{ranged(1, 6, 1, 7, "9")}, "{\n  a = 9;\n  b = 2;\n}\n"},
		"ranges in order":    {[]map[string]any{ranged(1, 0, 2, 0, ""), ranged(1, 2, 1, 3, "c")}, "{\n  c = 2;\n}\n"},
		"range after whole":  {[]map[string]any{whole("{ }"), ranged(0, 2, 0, 2, "x = 1; ")}, "{ x = 1; }"},
		"past the line end":  {[]map[string]any{ranged(1, 99, 1, 99, " # c")}, "{\n  a = 1; # c\n  b = 2;\n}\n"},
		"past the last line": {[]map[string]any{ranged(99, 0, 99, 5, "# end")}, text + "# end"},
		"everything":         {[]map[string]any{ranged(0, 0, 99, 0, "{ }")}, "{ }"},
		"end before start":   {[]map[string]any{ranged(2, 0, 1, 0, "")}, text},
		"negative":           {[]map[string]any{ranged(-1, -1, 0, 1, "[")}, "[\n  a = 1;\n  b = 2;\n}\n"},
		"none":               {[]map[string]any{}, text},
	} {
		t.Run(name, func(t *testing.T) {
			withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
				uri := mustURI(t, "/tmp/a.nix")
				openDocument(t, h, uri, text)
				changeText(t, h, uri, nil, tc.changes...)
				path, err := vfs.URIToPath(uri)
				if err != nil {
					t.Fatal(err)
				}
				if got := string(h.session.Snapshot().Open[path].File.Content()); got != tc.want {
					t.Errorf("text = %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// A client that sends no version, or null, still gets the diagnostics of its
// newest text, and no version it never sent.
func TestVersionlessDocument(t *testing.T) {
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		uri := mustURI(t, "/tmp/a.nix")
		openDocument(t, h, uri, "{ }")
		changeText(t, h, uri, nil, whole(brokenNix))
		quiet()
		w.want(t, uri, 1)
		if v := w.shown[uri].Version; v != nil {
			t.Errorf("version = %d, want none", *v)
		}
		changeText(t, h, uri, nil, whole("{ }"))
		quiet()
		w.want(t, uri, 0)
	})
}

var documentRequests = []string{
	lsp.MethodTextDocumentDocumentSymbol, lsp.MethodTextDocumentDefinition, lsp.MethodTextDocumentHover,
	lsp.MethodTextDocumentCompletion, lsp.MethodTextDocumentDocumentHighlight, lsp.MethodTextDocumentReferences,
	lsp.MethodTextDocumentFoldingRange, lsp.MethodTextDocumentCodeAction, lsp.MethodTextDocumentFormatting,
	lsp.MethodTextDocumentDocumentLink, lsp.MethodTextDocumentPrepareRename, lsp.MethodTextDocumentRename,
	lsp.MethodTextDocumentSelectionRange, lsp.MethodTextDocumentCodeLens, lsp.MethodTextDocumentInlayHint,
}

func TestBadParams(t *testing.T) {
	withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
		check := func(method, params string) {
			t.Helper()
			_, err := h.Handle(context.Background(), method, json.RawMessage(params))
			if rpc, ok := err.(*lsp.ResponseError); !ok || rpc.Code != -32602 {
				t.Errorf("%s %s: error = %v, want -32602", method, params, err)
			}
		}
		documents := append([]string{
			lsp.MethodTextDocumentDidOpen, lsp.MethodTextDocumentDidChange, lsp.MethodTextDocumentDidClose,
		}, documentRequests...)
		for _, method := range documents {
			check(method, `[]`)
			check(method, `{}`)
			check(method, `{"textDocument":{"uri":"https://example.com/a.nix"}}`)
		}
		for _, method := range []string{lsp.MethodInitialize, lsp.MethodWorkspaceSymbol, lsp.MethodCompletionItemResolve,
			lsp.MethodWorkspaceExecuteCommand, lsp.MethodWorkspaceDidChangeWatchedFiles} {
			check(method, `[]`)
		}
		check(lsp.MethodTextDocumentDidChange,
			`{"textDocument":{"uri":"file:///tmp/a.nix"},"contentChanges":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":0}},"text":"x"}]}`)
	})
}

// A list with nothing in it is [], also for a broken or missing file.
func TestEmptyListsAreNotNull(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ }")
	withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
		check := func(when string) {
			t.Helper()
			for _, name := range []string{"flake.nix", "empty.nix", "missing.nix"} {
				for _, method := range documentRequests {
					want := "[]"
					switch method {
					case lsp.MethodTextDocumentDefinition, lsp.MethodTextDocumentHover, lsp.MethodTextDocumentCompletion,
						lsp.MethodTextDocumentPrepareRename, lsp.MethodTextDocumentRename:
						want = "null"
					}
					result, err := h.Handle(context.Background(), method, positionParams(t, mustURI(t, filepath.Join(root, name)), 0, 0))
					if got := string(mustJSON(t, result)); err != nil || got != want {
						t.Errorf("%s, %s on %s = %s, %v, want %s", when, method, name, got, err, want)
					}
				}
			}
			result, err := h.Handle(context.Background(), lsp.MethodWorkspaceSymbol, mustJSON(t, map[string]any{"query": "nothing"}))
			if got := string(mustJSON(t, result)); err != nil || got != "[]" {
				t.Errorf("%s, workspace/symbol = %s, %v, want []", when, got, err)
			}
		}
		openDocument(t, h, mustURI(t, filepath.Join(root, "empty.nix")), "")
		check("before initialize")
		initWorkspace(t, h, root)
		check("after initialize")
	})
}

// VS Code rejects the whole answer if one symbol has a blank name.
func TestNoBlankSymbolNames(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.nix")
	const source = `{ "" = 1; "  " = 2; ${x} = 3; a."" = 4; = 5; ok = { "" = { inner = 6; }; }; }`
	writeFile(t, path, source)
	var walk func(t *testing.T, symbols []DocumentSymbol) (names []string)
	walk = func(t *testing.T, symbols []DocumentSymbol) (names []string) {
		for _, s := range symbols {
			if strings.TrimSpace(s.Name) == "" {
				t.Errorf("blank name in %+v", s)
			}
			names = append(append(names, s.Name), walk(t, s.Children)...)
		}
		return names
	}
	withHandler(t, func(t *testing.T, h *Handler, _ *wire) {
		initWorkspace(t, h, root)
		names := strings.Join(walk(t, requestDocumentSymbols(t, h, mustURI(t, path))), " ")
		if !strings.Contains(names, "ok") {
			t.Errorf("symbols = %q, want ok among them", names)
		}
		for _, s := range requestWorkspaceSymbols(t, h, "") {
			if strings.TrimSpace(s.Name) == "" {
				t.Errorf("blank workspace symbol %+v", s)
			}
		}
	})
}

// While the gate is taken no closed file is analyzed, and an open one is.
func TestOpenFilesSkipTheGate(t *testing.T) {
	root := t.TempDir()
	small, big, open := filepath.Join(root, "a.nix"), filepath.Join(root, "big.nix"), filepath.Join(root, "open.nix")
	writeFile(t, small, brokenNix)
	writeFile(t, big, brokenNix+strings.Repeat(" ", largeFile))
	writeFile(t, open, "{ }")
	withHandler(t, func(t *testing.T, h *Handler, w *wire) {
		// A channel from outside the bubble would hang synctest.Wait.
		defer func(old *gate) { closedFiles = old }(closedFiles)
		closedFiles = newGate(2)
		leave, err := closedFiles.enter(t.Context(), largeFile)
		if err != nil {
			t.Fatal(err)
		}
		send(t, h, lsp.MethodInitialize, map[string]any{"rootUri": mustURI(t, root)})
		openDocument(t, h, mustURI(t, open), brokenNix)
		quiet()
		w.want(t, mustURI(t, open), 1)
		w.want(t, mustURI(t, small), 0)
		w.want(t, mustURI(t, big), 0)
		leave()
		quiet()
		w.want(t, mustURI(t, small), 1)
		w.want(t, mustURI(t, big), 1)
		if n := len(closedFiles.turns); n != 0 {
			t.Errorf("%d turns still taken", n)
		}
	})
}
