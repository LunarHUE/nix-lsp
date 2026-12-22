package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/testkit/lspcheck"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// workspace has something for every request to find. The emoji and the CRLF file
// make a wrong position conversion visible.
var workspace = map[string]string{
	"flake.nix": `{
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  inputs.extra.url = "github:a/b";
  inputs.extra.inputs.nixpkg.follows = "nixpkgs";
  outputs = { self, nixpkgs, gone }: { x = import ./main.nix { inherit nixpkgs; }; };
}
`,
	"main.nix": `# 😀 comment
{ nixpkgs, unused ? 1, ... }@args:
let
  icon = "😀"; used = { a.b = 1; a.c = icon; };
  dead = 2; lib = nixpkgs.lib;
  inherit (used) a;
in
with lib;
rec {
  /* 😀 */ here = used.a.b + a.c;
  other = import ./other.nix { inherit here; };
  gone = import ./missing.nix;
  dup = 1; dup = 2;
  text = ''
    ${icon} 😀 ${toString here}
  '';
  f = x: { y, ... }: x + y + undefinedName;
}
`,
	"other.nix":  "{ here }:\r\nlet é = \"😀\"; z = here; in {\r\n  a = é;\r\n  b = [ z z ];\r\n}\r\n",
	"broken.nix": "{\n  a = \"😀\"\n  b = ;\n  c = { d = 1;\n",
	"empty.nix":  "",
}

// knownProblems lists the mistakes the server makes today, by method and by the
// path that lspcheck reports, without the list indexes. Do not add to it to make
// a change pass. An entry that no longer happens fails the test, so the list can
// only get shorter.
var knownProblems = map[string]bool{
	// A file with nothing to report gets null where the protocol wants a list.
	"textDocument/publishDiagnostics diagnostics": true,
}

var listIndex = regexp.MustCompile(`\[\d+\]`)

// fileURI returns the address of a file, which has another form on Windows.
func fileURI(t *testing.T, path string) string {
	t.Helper()
	uri, err := vfs.PathToURI(path)
	if err != nil {
		t.Fatal(err)
	}
	return uri
}

// TestResultsAreValid asks the real server everything it can answer about each
// file of the workspace, at every position, and checks the JSON it sends.
func TestResultsAreValid(t *testing.T) {
	root := t.TempDir()
	docs := map[string][]byte{}
	for name, text := range workspace {
		file := filepath.Join(root, name)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		docs[fileURI(t, file)] = []byte(text)
	}

	s := &session{t: t, process: start(t, 60*time.Second), docs: docs, seen: map[string]bool{}, answers: map[string]int{}}
	s.send(initialize("0", fileURI(t, root)))
	s.read("0", "initialize", "")
	s.send(notification("initialized"))
	for uri, text := range docs {
		s.send(call("", lsp.MethodTextDocumentDidOpen, map[string]any{"textDocument": map[string]any{
			"uri": uri, "languageId": "nix", "version": 1, "text": string(text),
		}}))
	}
	for uri, text := range docs {
		s.askAll(uri, text)
	}
	s.request(lsp.MethodWorkspaceSymbol, "", map[string]any{"query": "e"})

	s.send(request("-1", "shutdown"))
	s.read("-1", "shutdown", "")
	s.send(notification("exit"))
	s.read("", "exit", "")
	if code := s.wait(t); code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}

	for problem := range knownProblems {
		if !s.seen[problem] {
			t.Errorf("%s no longer happens: remove it from knownProblems", problem)
		}
	}
	// A server that answers null to everything has no invalid answers.
	for _, method := range append(positionMethods, lsp.MethodTextDocumentDocumentSymbol,
		lsp.MethodTextDocumentFoldingRange, lsp.MethodTextDocumentCodeAction,
		lsp.MethodWorkspaceSymbol, lsp.MethodTextDocumentPublishDiagnostics) {
		if s.answers[method] == 0 {
			t.Errorf("%s never had an answer that is not empty", method)
		}
	}
}

var positionMethods = []string{
	lsp.MethodTextDocumentDefinition,
	lsp.MethodTextDocumentHover,
	lsp.MethodTextDocumentCompletion,
	lsp.MethodTextDocumentDocumentHighlight,
	lsp.MethodTextDocumentReferences,
}

// session sends requests one at a time and checks everything the server sends.
type session struct {
	*process
	t      *testing.T
	docs   map[string][]byte
	lastID int
	seen   map[string]bool
	// answers counts the results of each method that are not empty.
	answers map[string]int
}

func (s *session) askAll(uri string, text []byte) {
	document := map[string]any{"uri": uri}
	s.request(lsp.MethodTextDocumentDocumentSymbol, uri, map[string]any{"textDocument": document})
	s.request(lsp.MethodTextDocumentFoldingRange, uri, map[string]any{"textDocument": document})

	index := textpos.NewIndex(text)
	var last textpos.Position
	for offset := range len(text) + 1 {
		position := index.PositionAt(offset)
		if offset > 0 && position == last {
			continue
		}
		last = position
		at := map[string]any{"line": position.Line, "character": position.Character}
		for _, method := range positionMethods {
			s.request(method, uri, map[string]any{
				"textDocument": document, "position": at, "context": map[string]any{"includeDeclaration": true},
			})
		}
		s.request(lsp.MethodTextDocumentCodeAction, uri, map[string]any{
			"textDocument": document, "range": map[string]any{"start": at, "end": at},
			"context": map[string]any{"diagnostics": []any{}},
		})
	}
}

func (s *session) request(method, uri string, params any) {
	s.lastID++
	id := fmt.Sprint(s.lastID)
	s.send(call(id, method, params))
	s.read(id, method, uri)
}

func (s *session) send(frame string) {
	s.t.Helper()
	if _, err := io.WriteString(s.stdin, frame); err != nil {
		s.t.Fatal(err)
	}
}

// read checks messages up to the reply to id. With no id it reads to the end of
// the output.
func (s *session) read(id, method, uri string) {
	s.t.Helper()
	for {
		body, err := s.stdout.ReadFrame()
		if err == io.EOF && id == "" {
			return
		}
		if err != nil {
			s.t.Fatalf("waiting for the reply to %s: %v", method, err)
		}
		var message struct {
			ID     json.RawMessage
			Method string
			Params json.RawMessage
			Result json.RawMessage
			Error  *lsp.ResponseError
		}
		if err := json.Unmarshal(body, &message); err != nil {
			s.t.Fatal(err)
		}
		if message.Method != "" {
			s.check(message.Method, "", message.Params)
			continue
		}
		if string(message.ID) != id {
			s.t.Fatalf("reply to %s while waiting for %s", message.ID, id)
		}
		if message.Error != nil {
			s.t.Errorf("%s failed: %s", method, message.Error.Message)
		}
		s.check(method, uri, message.Result)
		return
	}
}

func (s *session) check(method, uri string, body json.RawMessage) {
	s.t.Helper()
	if text := string(body); text != "null" && text != "[]" {
		s.answers[method]++
	}
	for _, problem := range lspcheck.Validate(uri, body, s.docs) {
		key := method + " " + listIndex.ReplaceAllString(problem.Path, "[]")
		if !knownProblems[key] && !s.seen[key] {
			s.t.Errorf("%s about %q: %s", method, uri, problem)
		}
		s.seen[key] = true
	}
}

// call is a request, or a notification if id is empty.
func call(id, method string, params any) string {
	message := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != "" {
		message["id"] = json.RawMessage(id)
	}
	body, err := json.Marshal(message)
	if err != nil {
		panic(err)
	}
	return frame(string(body))
}
