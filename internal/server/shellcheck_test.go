package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd/nixcmdtest"
)

// shellSession is a server with a fake shellcheck. It warns about each line with "bad"
// in it, on that word.
type shellSession struct {
	*captureNotifier
	handler *Handler
	t       *testing.T
	runner  *nixcmdtest.Runner
	uri     string
}

func fakeShellCheck(script string) string {
	var comments []string
	for i, line := range strings.Split(script, "\n") {
		if before, _, ok := strings.Cut(line, "bad"); ok {
			column := len([]rune(before)) + 1
			comments = append(comments, fmt.Sprintf(`{"line":%d,"endLine":%d,"column":%d,"endColumn":%d,"level":"warning","code":2068,"message":"Quote this."}`, i+1, i+1, column, column+3))
		}
	}
	return `{"comments":[` + strings.Join(comments, ",") + `]}`
}

func startShell(t *testing.T, reply func(ctx context.Context, script string) (string, error)) *shellSession {
	t.Helper()
	s := &shellSession{captureNotifier: &captureNotifier{messages: make(chan publishDiagnosticsParams, 1000)}, handler: NewHandler(), t: t}
	t.Cleanup(s.handler.Close)
	s.runner = &nixcmdtest.Runner{Reply: func(ctx context.Context, c nixcmd.Command) (string, error) {
		if reply != nil {
			return reply(ctx, c.Stdin)
		}
		return fakeShellCheck(c.Stdin), nil
	}}
	s.handler.shell.runner, s.handler.shell.delay = s.runner, time.Millisecond
	s.handler.shell.find = func(string) string { return "/bin/shellcheck" }
	s.handler.SetNotifier(s.captureNotifier)
	s.handler.EnableShellCheck()
	root := t.TempDir()
	s.uri = mustURI(t, filepath.Join(root, "a.nix"))
	writeFile(t, filepath.Join(root, "closed.nix"), "{ script = ''closed bad''; }")
	s.send(lsp.MethodInitialize, map[string]any{"rootUri": mustURI(t, root)})
	settle(t, s.handler)
	return s
}

func (s *shellSession) send(method string, params any) {
	s.t.Helper()
	if _, err := s.handler.Handle(context.Background(), method, mustJSON(s.t, params)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shellSession) open(text string) {
	s.t.Helper()
	s.send(lsp.MethodTextDocumentDidOpen, map[string]any{"textDocument": map[string]any{"uri": s.uri, "text": text, "version": 1}})
}

func (s *shellSession) change(version int, text string) {
	s.t.Helper()
	s.send(lsp.MethodTextDocumentDidChange, map[string]any{
		"textDocument": map[string]any{"uri": s.uri, "version": version}, "contentChanges": []any{map[string]any{"text": text}},
	})
}

// next returns the next diagnostics the client gets.
func (s *shellSession) next() publishDiagnosticsParams {
	s.t.Helper()
	select {
	case p := <-s.messages:
		return p
	case <-time.After(testTimeout):
		s.t.Fatal("no diagnostics came")
		return publishDiagnosticsParams{}
	}
}

// quiet waits until no check runs and nothing is left to publish.
func (s *shellSession) quiet() {
	s.t.Helper()
	waitUntil(s.t, "the checks", func() bool {
		settle(s.t, s.handler)
		h := &s.handler.shell
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, job := range h.jobs {
			if !job.done {
				return false
			}
		}
		return s.handler.session.Pending() == 0
	})
}

func (s *shellSession) shows() []string {
	s.t.Helper()
	s.quiet()
	diagnostics, _ := shown(s.handler, s.uri)
	return codesOf(diagnostics)
}

func (s *shellSession) want(codes ...string) {
	s.t.Helper()
	if got := s.shows(); !slices.Equal(got, codes) {
		s.t.Errorf("got %q, want %q", got, codes)
	}
}

const badPhase = "{\n  buildPhase = ''\n    é bad\n  '';\n}\n"

func TestShellCheckFinding(t *testing.T) {
	s := startShell(t, nil)
	s.open(badPhase)
	d := waitForDiagnosticCode(t, s.handler, s.uri, "SC2068")
	want := protocolRange{Start: protocolPosition{2, 6}, End: protocolPosition{2, 9}}
	if d.Range != want || d.Source != "shellcheck" || d.Severity != 2 || d.Message != "Quote this." {
		t.Errorf("got %+v", d)
	}
	if d.CodeDescription == nil || d.CodeDescription.Href != "https://www.shellcheck.net/wiki/SC2068" {
		t.Errorf("got %+v", d.CodeDescription)
	}
	s.quiet()
	runs := s.runner.Runs()
	if len(runs) != 1 || runs[0].Stdin != "é bad\n" || runs[0].Name != "/bin/shellcheck" {
		t.Errorf("got %+v", runs) // closed.nix is not checked
	}
}

func TestShellCheckDoesNotDelayOthers(t *testing.T) {
	release := make(chan struct{})
	s := startShell(t, func(ctx context.Context, script string) (string, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return fakeShellCheck(script), nil
	})
	s.open("let a = 1; in " + badPhase)
	if got := codesOf(s.next().Diagnostics); !slices.Equal(got, []string{static.CodeUnusedBinding}) {
		t.Fatalf("got %q first", got)
	}
	close(release)
	if got := codesOf(s.next().Diagnostics); !slices.Equal(got, []string{static.CodeUnusedBinding, "SC2068"}) {
		t.Errorf("got %q then", got)
	}
}

func TestShellCheckResultForOldText(t *testing.T) {
	release := make(chan struct{})
	s := startShell(t, func(_ context.Context, script string) (string, error) {
		if strings.Contains(script, "bad") {
			<-release
		}
		return fakeShellCheck(script), nil
	})
	s.open(badPhase)
	waitUntil(t, "the first run", func() bool { return len(s.runner.Runs()) == 1 })
	s.change(2, strings.Replace(badPhase, "bad", "good", 1))
	settle(t, s.handler)
	close(release)
	s.want()
	for len(s.messages) > 0 {
		if p := <-s.messages; len(p.Diagnostics) > 0 {
			t.Errorf("published %+v", p)
		}
	}
}

func TestShellCheckKeepsResults(t *testing.T) {
	s := startShell(t, nil)
	s.open(badPhase)
	s.want("SC2068")
	for len(s.messages) > 0 {
		<-s.messages
	}
	// The script moves, but its text and that of its copy are known.
	s.change(2, "# more\n"+strings.Replace(badPhase, "}", "  checkPhase = ''\n    é bad\n  '';\n}", 1))
	if p := s.next(); len(p.Diagnostics) != 2 || p.Diagnostics[0].Range.Start.Line != 3 || *p.Version != 2 {
		t.Errorf("got %+v", p)
	}
	s.want("SC2068", "SC2068")
	if runs := s.runner.Runs(); len(runs) != 1 {
		t.Errorf("%d runs", len(runs))
	}
}

func TestShellCheckIgnored(t *testing.T) {
	s := startShell(t, nil)
	for i, tc := range []struct {
		above string
		want  []string
	}{
		{"# nixls: ignore", nil},
		{"# nixls: ignore SC2068 -- why", nil},
		{"# nixls: ignore SC2069", []string{"SC2068"}},
		{"# nixls: ignore SC20", []string{"SC2068", "unknown-ignore-code"}},
	} {
		s.change(i+1, "{\n  "+tc.above+"\n"+badPhase[2:])
		if got := s.shows(); !slices.Equal(slices.Sorted(slices.Values(got)), tc.want) {
			t.Errorf("%s: got %q", tc.above, got)
		}
	}
	s.change(9, "# nixls: ignore-file SC2068\n"+badPhase)
	s.want()
}

func TestShellCheckSetting(t *testing.T) {
	s := startShell(t, nil)
	set := func(on bool) {
		s.send(lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{
			"settings": map[string]any{"nixls": map[string]any{"shellcheck": map[string]any{"enable": on}}},
		})
	}
	s.open(badPhase)
	s.want("SC2068")
	set(false)
	s.want()
	runs := len(s.runner.Runs())
	s.change(2, strings.Replace(badPhase, "é", "e", 1))
	s.want()
	if len(s.runner.Runs()) != runs {
		t.Error("it ran while it was off")
	}
	set(true)
	s.want("SC2068")
}

func TestShellCheckNotInstalled(t *testing.T) {
	s := startShell(t, nil)
	s.handler.shell.find = func(string) string { return "" }
	s.open(badPhase)
	s.want()
	if runs := s.runner.Runs(); len(runs) != 0 {
		t.Errorf("got %+v", runs)
	}
}

func TestShellCheckFailure(t *testing.T) {
	s := startShell(t, func(context.Context, string) (string, error) { return "", errors.New("it broke") })
	s.open(badPhase)
	s.want()
	s.change(2, "# more\n"+badPhase)
	s.want()
	if runs := s.runner.Runs(); len(runs) != 1 {
		t.Errorf("%d runs", len(runs))
	}
}

func TestShellCheckStopsWhenTheFileCloses(t *testing.T) {
	stopped := make(chan struct{})
	s := startShell(t, func(ctx context.Context, _ string) (string, error) {
		<-ctx.Done()
		close(stopped)
		return "", ctx.Err()
	})
	s.open(badPhase)
	waitUntil(t, "the run", func() bool { return len(s.runner.Runs()) == 1 })
	s.send(lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": s.uri}})
	select {
	case <-stopped:
	case <-time.After(testTimeout):
		t.Fatal("it still runs")
	}
}

func TestShellCheckNeverRunsFromTheWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs an executable file")
	}
	h := newTestHandler()
	t.Cleanup(h.Close)
	root, outside := t.TempDir(), t.TempDir()
	for _, dir := range []string{root, outside} {
		if err := os.WriteFile(filepath.Join(dir, "shellcheck"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.formatter.start(mustJSON(t, map[string]any{"rootUri": mustURI(t, root)}))
	file := filepath.Join(root, "a.nix")
	t.Setenv("PATH", root)
	if got := h.shell.find(file); got != "" {
		t.Errorf("found %s", got)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+outside)
	if got := h.shell.find(file); got != filepath.Join(outside, "shellcheck") {
		t.Errorf("found %q", got)
	}
}

func TestShellResultsStayBounded(t *testing.T) {
	r := shellResults{}
	for i := range 3 * maxShellResults {
		text := fmt.Sprint(i)
		r = r.with(shellResults{text: nil}, []string{"0", text})
	}
	if _, ok := r["0"]; !ok || len(r) > maxShellResults+1 {
		t.Errorf("%d results, own one kept: %v", len(r), ok)
	}
}
