package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd/nixcmdtest"
)

// editor is the client side of a connection that takes edits, messages and
// progress.
type editor struct {
	mu       sync.Mutex
	calls    []string
	edits    []applyEditParams
	messages []string
	// missing are the messages of nixls/nixMissing.
	missing  []string
	progress []map[string]any
	refuse   bool
	// onBegin runs when a progress begins, with its token.
	onBegin func(token string)
}

func (e *editor) Call(_ context.Context, method string, params, result any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, method)
	if p, ok := params.(applyEditParams); ok {
		e.edits = append(e.edits, p)
		return json.Unmarshal([]byte(map[bool]string{false: `{"applied":true}`, true: `{"applied":false}`}[e.refuse]), result)
	}
	return nil
}

func (e *editor) Notify(_ context.Context, method string, params any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	var decoded struct {
		Message string
		Token   string
		Value   map[string]any
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var begin func(string)
	e.mu.Lock()
	switch method {
	case "window/showMessage":
		e.messages = append(e.messages, decoded.Message)
	case "nixls/nixMissing":
		e.missing = append(e.missing, decoded.Message)
	case lsp.MethodProgress:
		if strings.HasPrefix(decoded.Token, "nix-lsp/run/") {
			e.progress = append(e.progress, decoded.Value)
			if decoded.Value["kind"] == "begin" {
				begin = e.onBegin
			}
		}
	}
	e.mu.Unlock()
	if begin != nil {
		begin(decoded.Token)
	}
	return nil
}

// message waits for a message holding text.
func (e *editor) message(t *testing.T, text string) {
	t.Helper()
	waitUntil(t, "message "+text, func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return slices.ContainsFunc(e.messages, func(m string) bool { return strings.Contains(m, text) })
	})
}

func (e *editor) called(method string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, m := range e.calls {
		if m == method {
			n++
		}
	}
	return n
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// nixSession is a handler on a workspace of its own, with a fake Nix.
type nixSession struct {
	*Handler
	t      *testing.T
	root   string
	nix    *nixcmdtest.Runner
	editor *editor
}

// startNix opens nothing. files maps names in the workspace to their content.
func startNix(t *testing.T, files map[string]string) *nixSession {
	t.Helper()
	s := &nixSession{Handler: NewHandler(), t: t, root: t.TempDir(), nix: &nixcmdtest.Runner{}, editor: &editor{}}
	t.Cleanup(s.Close)
	for name, content := range files {
		writeFile(t, filepath.Join(s.root, name), content)
	}
	s.Handler.nix.runner = s.nix
	s.Handler.nix.now = func() time.Time { return time.Unix(1704067200, 0).Add(43 * 24 * time.Hour) }
	s.SetCaller(s.editor)
	s.SetNotifier(s.editor)
	s.handle(lsp.MethodInitialize, map[string]any{
		"rootUri": mustURI(t, s.root),
		"capabilities": map[string]any{
			"window": map[string]any{"workDoneProgress": true},
			"workspace": map[string]any{
				"applyEdit":     true,
				"workspaceEdit": map[string]any{"documentChanges": true},
				"codeLens":      map[string]any{"refreshSupport": true},
				"inlayHint":     map[string]any{"refreshSupport": true},
			},
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *nixSession) handle(method string, params any) any {
	s.t.Helper()
	result, err := s.Handle(context.Background(), method, mustJSON(s.t, params))
	if err != nil {
		s.t.Fatalf("%s: %v", method, err)
	}
	return result
}

func (s *nixSession) uri(name string) string { return mustURI(s.t, filepath.Join(s.root, name)) }

func (s *nixSession) open(name, text string, version int) {
	s.t.Helper()
	s.handle(lsp.MethodTextDocumentDidOpen, map[string]any{
		"textDocument": map[string]any{"uri": s.uri(name), "text": text, "version": version},
	})
}

func (s *nixSession) change(name, text string, version int) {
	s.t.Helper()
	s.handle(lsp.MethodTextDocumentDidChange, map[string]any{
		"textDocument":   map[string]any{"uri": s.uri(name), "version": version},
		"contentChanges": []any{map[string]any{"text": text}},
	})
}

func (s *nixSession) run(command string, argument any) error {
	_, err := s.Handle(context.Background(), lsp.MethodWorkspaceExecuteCommand,
		mustJSON(s.t, map[string]any{"command": command, "arguments": []any{argument}}))
	return err
}

// click runs a command the server offered.
func (s *nixSession) click(c *Command) {
	s.t.Helper()
	if c == nil {
		s.t.Fatal("no command to click")
	}
	s.handle(lsp.MethodWorkspaceExecuteCommand, c)
}

const (
	nixFlake = `{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs";
    disko.url = "github:nix-community/disko";
    new.url = "github:a/new";
    same.follows = "nixpkgs";
  };
  outputs = { self, nixpkgs, disko, new, same }: { };
}
`
	nixLock = `{
  "version": 7, "root": "root",
  "nodes": {
    "root": { "inputs": { "nixpkgs": "nixpkgs", "disko": "disko", "same": ["nixpkgs"] } },
    "nixpkgs": { "locked": { "type": "github", "owner": "NixOS", "repo": "nixpkgs",
      "rev": "1a2b3c4d5e6f1a2b3c4d5e6f1a2b3c4d5e6f1a2b", "lastModified": 1704067200 } },
    "nixpkgs_2": { "locked": { "type": "github", "owner": "NixOS", "repo": "nixpkgs",
      "rev": "ffffffffffffffffffffffffffffffffffffffff", "lastModified": 1704067200 } },
    "disko": { "inputs": { "nixpkgs": "nixpkgs_2" }, "locked": { "type": "github", "owner": "nix-community", "repo": "disko",
      "rev": "abcdef0123456789aaaaaaaaaaaaaaaaaaaaaaaa", "lastModified": 1706745600 } }
  }
}`
)

func startFlake(t *testing.T) *nixSession {
	t.Helper()
	s := startNix(t, map[string]string{"flake.nix": nixFlake, "flake.lock": nixLock, "other.nix": nixFlake})
	s.open("flake.nix", nixFlake, 1)
	return s
}

// version answers `nix --version`, and other commands with reply.
func version(line string, reply func(context.Context, nixcmd.Command) (string, error)) func(context.Context, nixcmd.Command) (string, error) {
	return func(ctx context.Context, c nixcmd.Command) (string, error) {
		if slices.Equal(c.Args, []string{"--version"}) {
			if c.Dir != "/" {
				return "", errors.New("asked for the version outside /")
			}
			return line + "\n", nil
		}
		if reply == nil {
			return "", nil
		}
		return reply(ctx, c)
	}
}

func lastRun(t *testing.T, s *nixSession) nixcmd.Command {
	t.Helper()
	runs := s.nix.Runs()
	if len(runs) == 0 {
		t.Fatal("nothing ran")
	}
	return runs[len(runs)-1]
}

func TestUpdateCommands(t *testing.T) {
	for _, tc := range []struct{ name, version, command, input, want string }{
		{"by name", "nix (Nix) 2.35.2", commandUpdateInput, "disko", "flake update --no-accept-flake-config -- disko"},
		{"old Nix", "nix (Nix) 2.18.9", commandUpdateInput, "disko", "flake lock --no-accept-flake-config --update-input disko"},
		{"unknown Nix", "what", commandUpdateInput, "disko", "flake lock --no-accept-flake-config --update-input disko"},
		{"all", "nix (Nix) 2.35.2", commandUpdateInputs, "", "flake update --no-accept-flake-config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startFlake(t)
			s.nix.Reply = version(tc.version, func(_ context.Context, c nixcmd.Command) (string, error) {
				return "", os.WriteFile(filepath.Join(c.Dir, "flake.lock"),
					[]byte(strings.ReplaceAll(nixLock, "abcdef0", "7777777")), 0o600)
			})
			argument := map[string]any{"uri": s.uri("flake.nix")}
			if tc.input != "" {
				argument["name"] = tc.input
			}
			if err := s.run(tc.command, argument); err != nil {
				t.Fatal(err)
			}
			got := lastRun(t, s)
			if line := strings.Join(got.Args, " "); !strings.HasSuffix(line, " "+tc.want) || got.Dir != s.root || got.Name != "nix" {
				t.Errorf("ran %q %q in %s, want %q", got.Name, line, got.Dir, tc.want)
			}
			s.editor.message(t, "Updated")
			waitUntil(t, "the new revision", func() bool {
				return slices.ContainsFunc(lensTitles(s, "flake.nix"), func(l string) bool { return strings.Contains(l, "7777777") })
			})
			waitUntil(t, "refresh", func() bool {
				return s.editor.called(lsp.MethodWorkspaceCodeLensRefresh) > 0 && s.editor.called(lsp.MethodWorkspaceInlayHintRefresh) > 0
			})
			s.editor.mu.Lock()
			defer s.editor.mu.Unlock()
			if p := s.editor.progress; len(p) != 2 || p[0]["cancellable"] != true || p[1]["kind"] != "end" {
				t.Errorf("progress = %v", p)
			}
		})
	}
}

func TestUpdateChangesNothing(t *testing.T) {
	s := startFlake(t)
	s.nix.Reply = version("nix (Nix) 2.35.2", nil)
	if err := s.run(commandUpdateInput, map[string]any{"uri": s.uri("flake.nix"), "name": "disko"}); err != nil {
		t.Fatal(err)
	}
	s.editor.message(t, "already up to date")
}

func TestUpdateFailure(t *testing.T) {
	s := startFlake(t)
	s.nix.Reply = version("nix (Nix) 2.35.2", func(context.Context, nixcmd.Command) (string, error) {
		return "", errors.New("unable to download")
	})
	if err := s.run(commandUpdateInputs, map[string]any{"uri": s.uri("flake.nix")}); err != nil {
		t.Fatal(err)
	}
	s.editor.message(t, "unable to download")
}

// An editor that can offer to install Nix gets the failure as an offer, and
// another one as an error.
func TestUpdateWithoutNix(t *testing.T) {
	for _, offer := range []bool{false, true} {
		s := startFlake(t)
		s.configureNix(mustJSON(t, map[string]any{"initializationOptions": map[string]any{"installNix": offer}}))
		s.nix.Reply = func(context.Context, nixcmd.Command) (string, error) { return "", nixcmd.ErrNotInstalled }
		if err := s.run(commandUpdateInputs, map[string]any{"uri": s.uri("flake.nix")}); err != nil {
			t.Fatal(err)
		}
		if !offer {
			s.editor.message(t, "Nix is not installed")
			continue
		}
		waitUntil(t, "the offer", func() bool {
			s.editor.mu.Lock()
			defer s.editor.mu.Unlock()
			return len(s.editor.missing) == 1 && strings.Contains(s.editor.missing[0], "failed: Nix is not installed")
		})
		if len(s.editor.messages) != 0 {
			t.Errorf("messages besides the offer: %q", s.editor.messages)
		}
	}
}

func TestUpdateRefusals(t *testing.T) {
	s := startFlake(t)
	flakeURI := s.uri("flake.nix")
	for name, run := range map[string]struct {
		command  string
		argument any
	}{
		"no argument":       {commandUpdateInput, nil},
		"undeclared input":  {commandUpdateInput, map[string]any{"uri": flakeURI, "name": "nope"}},
		"flag":              {commandUpdateInput, map[string]any{"uri": flakeURI, "name": "--impure"}},
		"follows":           {commandUpdateInput, map[string]any{"uri": flakeURI, "name": "same"}},
		"another file":      {commandUpdateInput, map[string]any{"uri": s.uri("other.nix"), "name": "disko"}},
		"outside":           {commandUpdateInputs, map[string]any{"uri": "file:///etc/flake.nix"}},
		"another file, all": {commandUpdateInputs, map[string]any{"uri": s.uri("other.nix")}},
		"not a file":        {commandUpdateInputs, map[string]any{"uri": "https://example.org/flake.nix"}},
	} {
		t.Run(name, func(t *testing.T) { assertInvalidParams(t, s.run(run.command, run.argument)) })
	}
	s.change("flake.nix", nixFlake+"# more\n", 2)
	if err := s.run(commandUpdateInputs, map[string]any{"uri": flakeURI}); err != nil {
		t.Fatal(err)
	}
	s.editor.message(t, "Save flake.nix first")
	if runs := s.nix.Runs(); len(runs) != 0 {
		t.Errorf("ran %v", runs)
	}
}

// A second click while a command runs is refused, and cancelling the progress
// stops the first without an error message.
func TestCancelAndOneAtATime(t *testing.T) {
	s := startFlake(t)
	began := make(chan string, 1)
	s.editor.onBegin = func(token string) { began <- token }
	running := make(chan struct{})
	s.nix.Reply = version("nix (Nix) 2.35.2", func(ctx context.Context, _ nixcmd.Command) (string, error) {
		close(running)
		<-ctx.Done()
		return "", ctx.Err()
	})
	done := make(chan error, 1)
	argument := map[string]any{"uri": s.uri("flake.nix")}
	go func() { done <- s.run(commandUpdateInputs, argument) }()
	var token string
	select {
	case token = <-began:
	case <-time.After(10 * time.Second):
		t.Fatal("no progress began")
	}
	<-running
	if err := s.run(commandUpdateInputs, argument); err != nil {
		t.Fatal(err)
	}
	s.editor.message(t, "still running")
	s.handle(lsp.MethodWindowWorkDoneProgressCancel, map[string]any{"token": 7})
	s.handle(lsp.MethodWindowWorkDoneProgressCancel, map[string]any{"token": "other"})
	select {
	case <-done:
		t.Fatal("another token cancelled the command")
	case <-time.After(20 * time.Millisecond):
	}
	s.handle(lsp.MethodWindowWorkDoneProgressCancel, map[string]any{"token": token})
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop the command")
	}
	s.editor.mu.Lock()
	defer s.editor.mu.Unlock()
	if len(s.editor.messages) != 1 {
		t.Errorf("messages = %q", s.editor.messages)
	}
}
