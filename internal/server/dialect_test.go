package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const dialectSource = `{ a = builtins.warn "x" 1; b = 1 |> (x: x); }`

const (
	warnMissing = "builtins.warn needs Nix 2.23 or later, and this is Nix 2.18"
	pipeMissing = "needs Nix 2.24 or later, and this is Nix 2.18"
	pipeOff     = "needs the experimental feature 'pipe-operators', which is off in Nix 2.30"
)

// dialectWorkspace writes files, starts handler on them with the given
// initialize parameters, and returns the URI of each file.
func dialectWorkspace(t *testing.T, handler *Handler, files map[string]string, params map[string]any) map[string]string {
	t.Helper()
	root := t.TempDir()
	uris := map[string]string{}
	for name, text := range files {
		writeFile(t, filepath.Join(root, name), text)
		uris[name] = mustURI(t, filepath.Join(root, name))
	}
	all := map[string]any{"rootUri": mustURI(t, root)}
	for key, value := range params {
		all[key] = value
	}
	if _, err := handler.Handle(context.Background(), "initialize", mustJSON(t, all)); err != nil {
		t.Fatal(err)
	}
	settle(t, handler)
	return uris
}

func configure(t *testing.T, handler *Handler, settings any) {
	t.Helper()
	params := mustJSON(t, map[string]any{"settings": settings})
	if _, err := handler.Handle(context.Background(), "workspace/didChangeConfiguration", params); err != nil {
		t.Fatal(err)
	}
}

// waitForReports waits until uri has one diagnostic ending in each of want and no
// others.
func waitForReports(t *testing.T, handler *Handler, uri string, want ...string) {
	t.Helper()
	messages := func() ([]string, <-chan struct{}) {
		diagnostics, changed := shown(handler, uri)
		var got []string
		for _, d := range diagnostics {
			got = append(got, d.Message)
		}
		return got, changed
	}
	deadline := time.After(testTimeout)
	for {
		got, changed := messages()
		if slices.EqualFunc(got, want, strings.HasSuffix) {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("diagnostics = %q, want %q", got, want)
		}
	}
	settle(t, handler)
	if got, _ := messages(); !slices.EqualFunc(got, want, strings.HasSuffix) {
		t.Fatalf("diagnostics = %q in the end, want %q", got, want)
	}
}

func setting(version string) map[string]any {
	return map[string]any{"initializationOptions": map[string]any{"nixVersion": version}}
}

func TestDialectSetting(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	uris := dialectWorkspace(t, handler, map[string]string{"open.nix": dialectSource, "closed.nix": dialectSource}, setting("2.18"))
	openDocument(t, handler, uris["open.nix"], dialectSource)
	both := func(want ...string) {
		t.Helper()
		waitForReports(t, handler, uris["open.nix"], want...)
		waitForReports(t, handler, uris["closed.nix"], want...)
	}
	both(warnMissing, pipeMissing)

	// The features of a version nobody ran are unknown, so the pipe is fine.
	configure(t, handler, map[string]any{"nixls": map[string]any{"nixVersion": "2.31"}})
	both()
	configure(t, handler, map[string]any{"nixVersion": "nix-2.18"})
	both(warnMissing, pipeMissing)
	// Settings without the key change nothing, and "auto" goes back to a guess.
	configure(t, handler, map[string]any{"nixls": map[string]any{"other": 1}})
	configure(t, handler, nil)
	both(warnMissing, pipeMissing)
	configure(t, handler, map[string]any{"nixls": map[string]any{"nixVersion": "auto"}})
	both()
}

// fakeNix puts a `nix` on PATH that answers like version with features on. It
// returns a function that reads the calls it got, as "directory arguments".
func fakeNix(t *testing.T, version, features string) func() []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not run scripts by their first line")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!" + sh + `
echo "$PWD $*" >> '` + log + `'
case "$*" in
--version) echo '` + version + `' ;;
*"config show experimental-features") echo '` + features + `' ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "nix"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if found, err := exec.LookPath("nix"); err != nil || found != filepath.Join(dir, "nix") {
		t.Skip("the temporary directory does not allow programs")
	}
	return func() []string {
		data, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
}

func TestDialectDetected(t *testing.T) {
	calls := fakeNix(t, "nix (Nix) 2.30.1", "nix-command")
	handler := newTestHandler()
	defer handler.Close()
	handler.EnableNixDetection()
	flake := `{ outputs = { self }: { }; }`
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": dialectSource, "flake.nix": flake}, nil)
	waitForReports(t, handler, uris["a.nix"], pipeOff)
	waitForReports(t, handler, uris["flake.nix"], "needs the experimental feature 'flakes', which is off in Nix 2.30")

	// An explicit version of the same program keeps the features of the installed one.
	configure(t, handler, map[string]any{"nixVersion": "2.18"})
	waitForReports(t, handler, uris["a.nix"], warnMissing, pipeMissing)
	configure(t, handler, map[string]any{"nixVersion": "2.31"})
	waitForReports(t, handler, uris["a.nix"], strings.Replace(pipeOff, "2.30", "2.31", 1))
	// Lix has other features, so nothing is known about those.
	configure(t, handler, map[string]any{"nixVersion": "lix-2.95"})
	waitForReports(t, handler, uris["a.nix"])
	configure(t, handler, map[string]any{"nixVersion": "auto"})
	waitForReports(t, handler, uris["a.nix"], pipeOff)

	versions := 0
	for _, call := range calls() {
		if strings.HasPrefix(call, filepath.Dir(mustPath(t, uris["a.nix"]))) {
			t.Errorf("nix ran in the workspace: %s", call)
		}
		if strings.HasSuffix(call, " --version") {
			versions++
		}
	}
	if versions != 1 {
		t.Errorf("nix --version ran %d times, want 1", versions)
	}
}

func mustPath(t *testing.T, uri string) string {
	t.Helper()
	path, err := vfs.URIToPath(uri)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDialectFlakeFeatures(t *testing.T) {
	fakeNix(t, "nix (Nix) 2.30.1", "flakes")
	handler := newTestHandler()
	defer handler.Close()
	handler.EnableNixDetection()
	flake := func(features string) string {
		return `{ nixConfig.extra-experimental-features = "` + features + `"; outputs = { self }: { }; }`
	}
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": dialectSource, "flake.nix": flake("")}, nil)
	waitForReports(t, handler, uris["a.nix"], pipeOff)
	openDocument(t, handler, uris["flake.nix"], flake("pipe-operators"))
	waitForReports(t, handler, uris["a.nix"])
	openDocument(t, handler, uris["flake.nix"], flake("cgroups"))
	waitForReports(t, handler, uris["a.nix"], pipeOff)
}

// configClient is a client that has the settings on its side.
type configClient struct {
	recorder
	version  any
	asked    []string
	messages []string
}

func (c *configClient) Call(_ context.Context, method string, params, result any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.asked = append(c.asked, method+" "+string(data))
	if method == "workspace/configuration" {
		data, _ := json.Marshal([]any{map[string]any{"nixVersion": c.version}})
		return json.Unmarshal(data, result)
	}
	return nil
}

func (c *configClient) Notify(ctx context.Context, method string, params any) error {
	if method == "window/showMessage" {
		data, _ := json.Marshal(params)
		c.mu.Lock()
		c.messages = append(c.messages, string(data))
		c.mu.Unlock()
	}
	return c.recorder.Notify(ctx, method, params)
}

func TestDialectPulledFromClient(t *testing.T) {
	client := &configClient{version: "2.18"}
	handler := newTestHandler()
	defer handler.Close()
	handler.SetCaller(client)
	handler.SetNotifier(client)
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": dialectSource}, map[string]any{
		"capabilities": map[string]any{"workspace": map[string]any{
			"configuration": true, "didChangeConfiguration": map[string]any{"dynamicRegistration": true}}},
	})
	configure(t, handler, nil)
	waitForReports(t, handler, uris["a.nix"], warnMissing, pipeMissing)

	client.mu.Lock()
	client.version = "newest"
	client.mu.Unlock()
	configure(t, handler, nil)
	waitForReports(t, handler, uris["a.nix"])

	// The message has its own goroutine, so it can come after the diagnostics.
	messagesOf(client, 0, true)
	handler.Close()
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.messages) != 1 || !strings.Contains(client.messages[0], "newest") {
		t.Errorf("messages = %q, want one about the bad version", client.messages)
	}
	if !slices.ContainsFunc(client.asked, func(s string) bool {
		return strings.HasPrefix(s, "client/registerCapability") && strings.Contains(s, `"section":"nixls"`)
	}) {
		t.Errorf("the server did not ask for configuration changes: %q", client.asked)
	}
}

// slowClient answers each question for the settings with the next of answers.
type slowClient struct {
	recorder
	answers chan string
}

func (c *slowClient) Call(_ context.Context, _ string, _, result any) error {
	return json.Unmarshal([]byte(<-c.answers), result)
}

// TestOldSettingsStayOld stops the use of an answer halfway, while the editor
// answers the next question. The later answer has to win.
func TestOldSettingsStayOld(t *testing.T) {
	client := &slowClient{answers: make(chan string)}
	handler := newTestHandler()
	defer handler.Close()
	handler.SetCaller(client)
	handler.dialect.canPull = true

	handler.formatter.mu.Lock() // the first answer waits here
	handler.pullSettings()
	client.answers <- `[{"nixVersion": "2.18", "formatter": "x"}]`
	time.Sleep(20 * time.Millisecond)
	handler.pullSettings()
	client.answers <- `[{"nixVersion": "2.24"}]`
	time.Sleep(20 * time.Millisecond)
	handler.formatter.mu.Unlock()

	handler.Close() // waits for both
	if got := handler.session.Snapshot().Dialect.Name(); !strings.Contains(got, "2.24") {
		t.Errorf("the settings are for %q, want the last answer, 2.24", got)
	}
}

func TestBuiltinHover(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	src := `{ a = builtins.warn "x" 1; b = toString 1; inherit (builtins) getFlake; c = lib.warn; }`
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": src}, setting("2.18"))
	openDocument(t, handler, uris["a.nix"], src)
	for _, tt := range []struct {
		name  string
		which int
		want  []string
	}{
		{"warn", 0, []string{"builtins.warn e1 e2", "Needs Nix 2.23 or later, Lix 2.95 or later.", "Not available here: needs Nix 2.23 or later, and this is Nix 2.18."}},
		{"toString", 0, []string{"toString e", "Convert"}},
		{"getFlake", 0, []string{"builtins.getFlake args", "experimental feature 'flakes'"}},
		{"warn", 1, nil},
	} {
		line, char := posOf(t, src, tt.name, tt.which)
		hover := requestHover(t, handler, uris["a.nix"], line, char+1)
		if tt.want == nil {
			if hover != nil {
				t.Errorf("%s %d: hover = %q, want none", tt.name, tt.which, hover.Contents.Value)
			}
			continue
		}
		if hover == nil {
			t.Errorf("%s: no hover", tt.name)
			continue
		}
		for _, want := range tt.want {
			if !strings.Contains(hover.Contents.Value, want) {
				t.Errorf("%s: hover lacks %q:\n%s", tt.name, want, hover.Contents.Value)
			}
		}
	}
}

func TestBuiltinCompletion(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	src := `{ a = builtins.wa; b = builtins.conv; c = builtins.ma; }`
	uris := dialectWorkspace(t, handler, map[string]string{"a.nix": src}, setting("2.18"))
	openDocument(t, handler, uris["a.nix"], src)
	at := func(name string) *CompletionList {
		line, char := posAfter(t, src, name)
		return requestCompletionList(t, handler, uris["a.nix"], line, char)
	}
	warn := itemByLabel(t, at("builtins.wa"), "warn")
	if warn.Detail != "needs Nix 2.23 or later, and this is Nix 2.18" || !strings.HasPrefix(warn.SortText, "1") {
		t.Errorf("warn = %+v", warn)
	}
	if doc := requestResolve(t, handler, warn).Documentation; doc == nil || !strings.Contains(doc.Value, "Needs Nix 2.23 or later") {
		t.Errorf("documentation of warn = %+v", doc)
	}
	mapItem := itemByLabel(t, at("builtins.ma"), "map")
	if mapItem.Detail != "" || !strings.HasPrefix(mapItem.SortText, "0") || mapItem.TextEdit.NewText != "map" {
		t.Errorf("map = %+v", mapItem)
	}
}
