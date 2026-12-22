package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeFormatter writes a program that runs body with sh.
func fakeFormatter(t *testing.T, path, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not run scripts by their first line")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!"+sh+"\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func formatRequest(t *testing.T, ctx context.Context, handler *Handler, uri string) ([]TextEdit, error) {
	t.Helper()
	result, err := handler.Handle(ctx, "textDocument/formatting", mustJSON(t, map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"options":      map[string]any{"tabSize": 2, "insertSpaces": true},
	}))
	if result == nil {
		return nil, err
	}
	return result.([]TextEdit), err
}

// messagesOf waits until client has more than from messages, or for a moment
// when none is expected, and returns the new ones.
func messagesOf(client *configClient, from int, expected bool) []string {
	wait := 50 * time.Millisecond
	if expected {
		wait = 10 * time.Second
	}
	for end := time.Now().Add(wait); ; time.Sleep(5 * time.Millisecond) {
		client.mu.Lock()
		messages := append([]string(nil), client.messages[from:]...)
		client.mu.Unlock()
		if time.Now().After(end) || expected && len(messages) > 0 {
			return messages
		}
	}
}

func TestFormatting(t *testing.T) {
	base := t.TempDir()
	root, bin, empty := filepath.Join(base, "repo"), filepath.Join(base, "bin"), filepath.Join(base, "empty")
	sed, err := exec.LookPath("sed")
	if err != nil {
		t.Skip("no sed")
	}
	fakeFormatter(t, filepath.Join(bin, "nixfmt"), "'"+sed+"' 's/^a/  a/'")
	fakeFormatter(t, filepath.Join(bin, "other"), "'"+sed+"' \"s/1/$1/\"")
	fakeFormatter(t, filepath.Join(bin, "fails"), "echo 'bad thing' >&2; exit 1")
	fakeFormatter(t, filepath.Join(bin, "help"), "echo 'Usage: help [FILE]... {'")
	ran := filepath.Join(base, "ran")
	fakeFormatter(t, filepath.Join(root, "bin", "nixfmt"), "echo 1; echo ran > '"+ran+"'")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "another")
	fakeFormatter(t, filepath.Join(outside, "bin", "nixfmt"), "echo 1; echo ran > '"+ran+"'")
	if err := os.MkdirAll(filepath.Join(outside, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	client := &configClient{}
	handler := NewHandler()
	defer handler.Close()
	handler.SetNotifier(client)
	initWorkspace(t, handler, root)
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	outsideURI := mustURI(t, filepath.Join(outside, "sub", "a.nix"))
	source := "{\na = 1;\n}\n"
	openDocument(t, handler, uri, source)
	openDocument(t, handler, outsideURI, source)

	for _, test := range []struct {
		name, path string
		setting    any
		uri        string
		want       string // the result, or empty for no change
		edits      int
		message    string
	}{
		{"on PATH", bin, "", uri, "{\n  a = 1;\n}\n", 1, ""},
		{"setting with arguments", bin, "other 23", uri, "{\na = 23;\n}\n", 1, ""},
		{"setting as a list", bin, []string{"other", "2 3"}, uri, "{\na = 2 3;\n}\n", 1, ""},
		{"nothing to change", bin, "other 1", uri, "", 0, ""},
		{"fails", bin, "fails", uri, "", 0, "fails failed: bad thing"},
		{"prints something else", bin, "help", uri, "", 0, "help printed text that is not valid Nix"},
		{"none", empty, "", uri, "", 0, "No Nix formatter found. Install nixfmt"},
		{"from the opened folder", filepath.Join(root, "bin"), "", uri, "", 0, "No Nix formatter found"},
		{"setting in the opened folder", empty, filepath.Join(root, "bin", "nixfmt"), uri, "", 0, "is inside the opened folder"},
		{"from the repository of a file elsewhere", filepath.Join(outside, "bin"), "", outsideURI, "", 0, "No Nix formatter found"},
		{"bad setting", bin, 5, uri, "", 0, "nixls.formatter must be a text or a list of texts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PATH", test.path)
			handler.formatter.missing.Store(false)
			configure(t, handler, map[string]any{"nixls": map[string]any{"formatter": test.setting}})
			client.mu.Lock()
			from := len(client.messages)
			client.mu.Unlock()
			edits, err := formatRequest(t, context.Background(), handler, test.uri)
			if err != nil {
				t.Fatal(err)
			}
			if len(edits) != test.edits {
				t.Errorf("edits = %+v, want %d", edits, test.edits)
			}
			if test.want != "" {
				if got := applyEdits(t, source, edits); got != test.want {
					t.Errorf("result = %q, want %q", got, test.want)
				}
			}
			messages := messagesOf(client, from, test.message != "")
			if test.message == "" && len(messages) != 0 || test.message != "" && (len(messages) != 1 || !strings.Contains(messages[0], test.message)) {
				t.Errorf("messages = %q, want one with %q", messages, test.message)
			}
		})
	}

	// An editor that formats on save asks each time, and is told once.
	t.Setenv("PATH", empty)
	configure(t, handler, map[string]any{"nixls": map[string]any{"formatter": ""}})
	handler.formatter.missing.Store(false)
	from := len(messagesOf(client, 0, false))
	for range 3 {
		if _, err := formatRequest(t, context.Background(), handler, uri); err != nil {
			t.Fatal(err)
		}
	}
	configure(t, handler, map[string]any{"nixls": map[string]any{"formatter": "gone"}})
	if _, err := formatRequest(t, context.Background(), handler, uri); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); len(messagesOf(client, from, false)) < 2 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if got := messagesOf(client, from, false); len(got) != 2 {
		t.Errorf("messages = %q, want one for no formatter and one for the bad setting", got)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("a program of the opened folder ran")
	}
}

func TestFormattingStops(t *testing.T) {
	base := t.TempDir()
	started := filepath.Join(base, "started")
	fakeFormatter(t, filepath.Join(base, "bin", "slow"), "echo > '"+started+"'; read x; while :; do :; done")
	fakeFormatter(t, filepath.Join(base, "bin", "waits"), "echo > '"+started+"2'; while ! [ -e '"+started+"3' ]; do :; done; echo 2")
	client := &configClient{}
	handler := NewHandler()
	defer handler.Close()
	handler.SetNotifier(client)
	root := filepath.Join(base, "repo")
	writeFile(t, filepath.Join(root, "a.nix"), "1\n")
	initWorkspace(t, handler, root)
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	openDocument(t, handler, uri, "1\n")
	waitFor := func(path string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				return
			}
			if time.Now().After(end) {
				t.Fatal("the formatter did not start")
			}
		}
	}

	configure(t, handler, map[string]any{"formatter": filepath.Join(base, "bin", "slow")})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		waitFor(started)
	}()
	if edits, err := formatRequest(t, ctx, handler, uri); len(edits) != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("got %v and error %v, want only a cancelled one", edits, err)
	}

	// The output is for a text that is no longer there.
	configure(t, handler, map[string]any{"formatter": filepath.Join(base, "bin", "waits")})
	go func() {
		waitFor(started + "2")
		handler.Handle(context.Background(), "textDocument/didChange", mustJSON(t, map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": 2},
			"contentChanges": []any{map[string]any{"text": "11\n"}},
		}))
		writeFile(t, started+"3", "")
	}()
	if edits, err := formatRequest(t, context.Background(), handler, uri); len(edits) != 0 || err != nil {
		t.Errorf("got %v and error %v, want nothing after an edit", edits, err)
	}
	if messages := messagesOf(client, 0, false); len(messages) != 0 {
		t.Errorf("messages = %q, want none", messages)
	}
}
