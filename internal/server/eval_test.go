package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
)

const (
	fakeNixEnv = "NIXLS_SERVER_FAKE_NIX"
	fakeStore  = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-source"
)

// TestMain lets this test binary stand in for nix.
func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeNixEnv); dir != "" && filepath.Base(os.Args[0]) == "nix" {
		fakeEvaluator(dir)
		return
	}
	os.Exit(m.Run())
}

var askedFor = regexp.MustCompile(`nixls__lib\.(\w+)`)

// fakeEvaluator answers from the files in dir: <question>.json, or <question>.err
// for a failure. An option has a file of its own, as in option-a.b.json, and a git
// revision has files that start with rev-. <question>.wait makes it wait until the
// file is gone, and <question>.eat makes it use memory.
func fakeEvaluator(dir string) {
	prefix := ""
	read := func(name string) string {
		text, _ := os.ReadFile(filepath.Join(dir, name))
		return string(text)
	}
	log := func(line string) {
		if f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	log("run " + os.Args[1])
	if os.Args[1] == "flake" {
		fmt.Printf(`{"path":%q}`, fakeStore)
		return
	}
	if os.Args[1] == "build" {
		for read("build.wait") != "" {
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Fprint(os.Stderr, read("build.err"))
		os.Exit(1)
	}
	if strings.Contains(os.Args[len(os.Args)-1], "rev=") {
		prefix = "rev-"
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		line := in.Text()
		if mark, ok := strings.CutSuffix(line, `E"`); ok {
			fmt.Println(mark + `E"`)
			continue
		}
		mark, expr, ok := strings.Cut(line, `R" + builtins.toJSON (`)
		if !ok {
			continue
		}
		question, answer := "other", "1"
		switch m := askedFor.FindStringSubmatch(expr); {
		case strings.Contains(expr, "currentSystem"):
			question, answer = "probe", "false"
		case strings.HasPrefix(expr, "{ nixos"):
			question = "hosts"
		case strings.HasPrefix(expr, "nixls__hash."):
			question, _, _ = strings.Cut(strings.TrimPrefix(expr, "nixls__hash."), " ")
			answer = "[]"
		case m != nil && m[1] == "option":
			question, answer = "option", `{"found":false}`
			files, _ := filepath.Glob(filepath.Join(dir, "option-*.json"))
			for _, file := range files {
				name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "option-"), ".json")
				if strings.Contains(expr, `[\"`+strings.ReplaceAll(name, ".", `\",\"`)+`\"]`) {
					question = "option-" + name
				}
			}
		case m != nil:
			question = m[1]
			if question == "users" {
				answer = "[]"
			}
		}
		question = prefix + question
		host := ""
		for _, name := range []string{"box", "lap"} {
			if strings.Contains(expr, `\"`+name+`\"`) {
				host = " " + name
			}
		}
		log("ask " + question + host)
		for read(question+".wait") != "" {
			time.Sleep(5 * time.Millisecond)
		}
		for kept := [][]byte{}; read(question+".eat") != ""; time.Sleep(5 * time.Millisecond) {
			kept = append(kept, slices.Repeat([]byte{1}, 8<<20))
			runtime.KeepAlive(kept)
		}
		if text := read(question + ".err"); text != "" {
			fmt.Println(text)
			continue
		}
		if text := read(question + ".json"); text != "" {
			answer = strings.ReplaceAll(text, "\n", "")
		}
		fmt.Println(mark + "R" + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "${", `\${`).Replace(answer) + `"`)
	}
}

// evalClient is an editor with one workspace, a fake nix, and what it was sent.
type evalClient struct {
	recorder
	t       *testing.T
	dir     string // what the fake nix reads
	cache   string
	root    string
	handler *Handler
	sentMu  sync.Mutex
	sent    []string
	states  []string // the content of each nixls/evalState
}

func (c *evalClient) Notify(ctx context.Context, method string, params any) error {
	if method == "nixls/evalState" {
		c.sentMu.Lock()
		c.states = append(c.states, string(mustJSON(c.t, params)))
		c.sentMu.Unlock()
	}
	switch message := params.(type) {
	case map[string]any:
		c.record(method, message["message"])
	case map[string]string:
		c.record(method, message["message"])
	}
	return c.recorder.Notify(ctx, method, params)
}

func (c *evalClient) record(method string, message any) {
	c.sentMu.Lock()
	defer c.sentMu.Unlock()
	c.sent = append(c.sent, fmt.Sprint(method, ": ", message))
}

// messages returns the messages that contain part.
func (c *evalClient) messages(part string) []string {
	c.sentMu.Lock()
	defer c.sentMu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.sent), func(s string) bool { return !strings.Contains(s, part) })
}

// state returns the last state that the server announced.
func (c *evalClient) state() string {
	c.sentMu.Lock()
	defer c.sentMu.Unlock()
	if len(c.states) == 0 {
		return ""
	}
	return c.states[len(c.states)-1]
}

func newEvalClient(t *testing.T, files map[string]string) *evalClient {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("there is no nix")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	c := &evalClient{t: t, dir: t.TempDir(), cache: t.TempDir()}
	if c.root, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "nix")); err != nil {
		t.Skip(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeNixEnv, c.dir)
	writeFile(t, filepath.Join(c.root, "flake.nix"), "{\n  outputs = _: {\n    nixosConfigurations.box = 1;\n  };\n}\n")
	for name, text := range files {
		writeFile(t, filepath.Join(c.root, name), text)
	}
	c.answer("hosts.json", `{"nixosConfigurations":["box"],"darwinConfigurations":[],"homeConfigurations":[]}`)
	c.answer("check.json", `"/nix/store/x.drv"`)
	return c
}

func (c *evalClient) answer(name, text string) { writeFile(c.t, filepath.Join(c.dir, name), text) }

func (c *evalClient) remove(name string) {
	if err := os.Remove(filepath.Join(c.dir, name)); err != nil {
		c.t.Fatal(err)
	}
}

// start opens the workspace with these evaluation settings. more holds the names and
// the values of other options.
func (c *evalClient) start(settings map[string]any, more ...any) {
	c.t.Helper()
	c.handler = NewHandler()
	c.t.Cleanup(c.handler.Close)
	c.handler.SetNotifier(c)
	c.handler.enableEvaluation(c.cache)
	options := map[string]any{"eval": settings}
	for pair := range slices.Chunk(more, 2) {
		options[pair[0].(string)] = pair[1]
	}
	if _, err := c.handler.Handle(c.t.Context(), "initialize", mustJSON(c.t, map[string]any{
		"rootUri": mustURI(c.t, c.root), "initializationOptions": options,
	})); err != nil {
		c.t.Fatal(err)
	}
	if err := c.handler.keeper.WaitIdle(c.t.Context()); err != nil {
		c.t.Fatal(err)
	}
}

var evalOn = map[string]any{"enable": true, "workspaceTrusted": true}

func (c *evalClient) uri(name string) string { return mustURI(c.t, filepath.Join(c.root, name)) }

func (c *evalClient) save(name, text string) {
	c.t.Helper()
	writeFile(c.t, filepath.Join(c.root, name), text)
	params := mustJSON(c.t, map[string]any{"textDocument": map[string]any{"uri": c.uri(name)}})
	if _, err := c.handler.Handle(c.t.Context(), lsp.MethodTextDocumentDidSave, params); err != nil {
		c.t.Fatal(err)
	}
}

func (c *evalClient) command(name string, args ...any) (map[string]any, error) {
	c.t.Helper()
	if args == nil {
		args = []any{}
	}
	result, err := c.handler.Handle(c.t.Context(), lsp.MethodWorkspaceExecuteCommand,
		mustJSON(c.t, map[string]any{"command": name, "arguments": args}))
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(mustJSON(c.t, result), &decoded); err != nil {
		c.t.Fatalf("%s returned %v", name, result)
	}
	return decoded, nil
}

func (c *evalClient) log(part string) []string {
	text, _ := os.ReadFile(filepath.Join(c.dir, "log"))
	return slices.DeleteFunc(strings.Split(string(text), "\n"), func(s string) bool {
		return s == "" || !strings.Contains(s, part)
	})
}

// evalPatience only matters to a test that fails. Each question starts a process,
// which takes seconds on a busy machine.
const evalPatience = time.Minute

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(evalPatience); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened: " + what)
		}
	}
}

// hoverWith repeats a hover until its text contains part.
func (c *evalClient) hoverWith(name string, line, character int, part string) string {
	c.t.Helper()
	text := ""
	for end := time.Now().Add(evalPatience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if hover := requestHover(c.t, c.handler, c.uri(name), line, character); hover != nil {
			if text = hover.Contents.Value; strings.Contains(text, part) {
				return text
			}
		}
	}
	c.t.Fatalf("no hover with %q, only:\n%s", part, text)
	return ""
}

const hostNix = "{ lib, ... }: {\n  networking.hostName = \"box\";\n  services.x.enable = true;\n}\n"

const hostNameOption = `{"found":true,"loc":["networking","hostName"],"rest":[],"type":"string","description":"The name.","hasDefault":true,"default":"nixos","prio":50,"set":true,"hasValue":true,"value":"box",
"definitions":[{"file":"` + fakeStore + `/host.nix","prio":50,"value":"box"},{"file":"` + fakeStore + `/dir (a)/b.nix","prio":50,"value":"box"}],
"declarations":["/nix/store/9999456789abcdfghijklmnpqrsvwxyz-source/nixos/modules/x.nix"]}`

// Nothing may run before the user has turned evaluation on and the editor has
// said that the workspace is trusted.
func TestEvalNeedsConsent(t *testing.T) {
	for name, settings := range map[string]map[string]any{
		"nothing sent":     nil,
		"only enabled":     {"enable": true},
		"only trusted":     {"workspaceTrusted": true},
		"not trusted":      {"enable": true, "workspaceTrusted": false},
		"not enabled":      {"enable": false, "workspaceTrusted": true},
		"trust is no bool": {"enable": true, "workspaceTrusted": "yes"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newEvalClient(t, map[string]string{"host.nix": hostNix})
			c.answer("option-networking.hostName.json", hostNameOption)
			c.start(settings)
			handle := func(method string, params any) {
				if _, err := c.handler.Handle(t.Context(), method, mustJSON(t, params)); err != nil {
					t.Fatal(err)
				}
			}
			// The editor may pass on settings of the workspace here.
			handle(lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{"settings": map[string]any{
				"nixls": map[string]any{"eval": evalOn}, "eval": evalOn}})
			requestHover(t, c.handler, c.uri("host.nix"), 1, 16)
			requestDefinition(t, c.handler, c.uri("host.nix"), 1, 16)
			c.save("host.nix", hostNix+"\n")
			for _, command := range []string{"nix-lsp.evalPreview", "nix-lsp.evalHosts", "nix-lsp.evalSelectHost", "nix-lsp.evalTrace"} {
				if _, err := c.command(command); err == nil || !strings.Contains(err.Error(), "nixls.eval.enable") {
					t.Errorf("%s: %v, want an error that names the setting", command, err)
				}
			}
			time.Sleep(evalDebounce + 100*time.Millisecond)
			if log := c.log(""); len(log) > 0 {
				t.Errorf("nix ran without consent: %q", log)
			}
		})
	}
}

func TestEvalHover(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix, "dir (a)/b.nix": "{\n  networking = {\n    hostName = \"box\";\n  };\n}\n"})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(evalOn)
	text := c.hoverWith("host.nix", 1, 16, "Value in `box`")
	for _, want := range []string{
		"networking.hostName", "The name.", "```nix\n\"box\"\n```", "Set in 2 places", "`mkForce`",
		"[host.nix:2](" + c.uri("host.nix") + "#L2)",
		"b.nix:3](", "%28a%29/b.nix#L3)", "Lower priorities",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	// What is not an option stays as it is.
	if hover := requestHover(t, c.handler, c.uri("host.nix"), 0, 3); hover != nil && strings.Contains(hover.Contents.Value, "Value in") {
		t.Errorf("a hover on a name that is no option: %v", hover)
	}
}

func TestEvalHoverDoesNotWait(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.answer("option-networking.hostName.wait", "x")
	c.start(evalOn)
	c.handler.options.WantFile(optionsFile(t, `{"networking.hostName":{"loc":["networking","hostName"],"type":"string","description":"d","declarations":[]}}`))
	c.hoverWith("host.nix", 1, 16, "Still evaluating")
	// A busy machine slows some tries, a hover that waits all of them.
	var took time.Duration
	for range 5 {
		began := time.Now()
		requestHover(t, c.handler, c.uri("host.nix"), 1, 16)
		if took = time.Since(began); took <= evalHoverWait+time.Second {
			break
		}
	}
	if took > evalHoverWait+time.Second {
		t.Errorf("the hover took %v, five times", took)
	}
	c.remove("option-networking.hostName.wait")
	c.hoverWith("host.nix", 1, 16, "Value in `box`")
}

func TestEvalDefinition(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix, "dir (a)/b.nix": "{\n  networking = {\n    hostName = \"box\";\n  };\n}\n"})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(evalOn)
	var got []Location
	eventually(t, "both definitions", func() bool {
		params := fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":1,"character":16}}`, c.uri("host.nix"))
		result, err := c.handler.Handle(t.Context(), "textDocument/definition", json.RawMessage(params))
		if err != nil {
			t.Fatal(err)
		}
		got, _ = result.([]Location) // one location until the evaluation is done
		return len(got) == 2
	})
	if got[0].URI != c.uri("host.nix") || got[0].Range.Start.Line != 1 || got[1].URI != c.uri("dir (a)/b.nix") || got[1].Range.Start.Line != 2 {
		t.Errorf("definitions are %+v", got)
	}
}

func evalProblems(c *evalClient, name string) []protocolDiagnostic {
	diagnostics, _ := shown(c.handler, c.uri(name))
	return slices.DeleteFunc(slices.Clone(diagnostics), func(d protocolDiagnostic) bool { return d.Code != codes.CodeEvalError })
}

func TestEvalDiagnostics(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix, "other.nix": "{ }\n"})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(evalOn)
	openDocument(t, c.handler, c.uri("host.nix"), hostNix)
	c.hoverWith("host.nix", 1, 16, "Value in")
	c.answer("check.err", "error:\n       … while evaluating\n         at "+fakeStore+"/host.nix:3:23:\n            2| a\n\n       error: undefined variable 'treu'")
	c.save("host.nix", hostNix+"\n")
	eventually(t, "the diagnostic", func() bool { return len(evalProblems(c, "host.nix")) == 1 })
	d := evalProblems(c, "host.nix")[0]
	if d.Range.Start != (protocolPosition{Line: 2, Character: 22}) || d.Range.End.Line != 2 || d.Severity != 1 ||
		!strings.Contains(d.Message, "undefined variable 'treu'") || !strings.Contains(d.Message, "box") {
		t.Errorf("the diagnostic is %+v", d)
	}
	if trace, err := c.command("nix-lsp.evalTrace"); err != nil || !strings.Contains(fmt.Sprint(trace["trace"]), "while evaluating") {
		t.Errorf("the trace is %v, %v", trace, err)
	}

	// It follows its line while the user types, and goes when the line changes.
	change := func(text string) {
		if _, err := c.handler.Handle(t.Context(), lsp.MethodTextDocumentDidChange, mustJSON(t, map[string]any{
			"textDocument": map[string]any{"uri": c.uri("host.nix")}, "contentChanges": []any{map[string]any{"text": text}},
		})); err != nil {
			t.Fatal(err)
		}
	}
	change("# new\n" + hostNix)
	eventually(t, "the diagnostic to move", func() bool {
		problems := evalProblems(c, "host.nix")
		return len(problems) == 1 && problems[0].Range.Start.Line == 3
	})
	change(strings.Replace(hostNix, "enable = true", "enable = false", 1))
	eventually(t, "the diagnostic to go", func() bool { return len(evalProblems(c, "host.nix")) == 0 })

	// A failed assertion names an option but no file. This one is in a closed file.
	c.answer("check.err", "error:\n       Failed assertions:\n       - services.z.port must be set")
	c.save("other.nix", "{\n  services.z.enable = true;\n  services.z.port = 1;\n}\n")
	eventually(t, "the diagnostic in the other file", func() bool {
		problems := evalProblems(c, "other.nix")
		return len(problems) == 1 && problems[0].Range.Start.Line == 2
	})
	c.remove("check.err")
	c.save("other.nix", "{ }\n")
	eventually(t, "the diagnostics to go", func() bool { return len(evalProblems(c, "other.nix")) == 0 })
}

func TestEvalHosts(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("hosts.json", `{"nixosConfigurations":["box","lap"],"darwinConfigurations":[],"homeConfigurations":["me"]}`)
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(evalOn)
	eventually(t, "the hint", func() bool { return len(c.messages("lap")) == 1 })
	if hint := c.messages("lap")[0]; !strings.Contains(hint, "box") || !strings.Contains(hint, "me") {
		t.Errorf("the hint is %q", hint)
	}
	known, err := c.command("nix-lsp.evalHosts")
	if err != nil || len(known["hosts"].([]any)) != 3 || known["selected"].(map[string]any)["name"] != "box" {
		t.Fatalf("the hosts are %v, %v", known, err)
	}
	if _, err := c.command("nix-lsp.evalSelectHost", "nope"); err == nil || !strings.Contains(err.Error(), "box, lap, me") {
		t.Errorf("an unknown host: %v", err)
	}
	if _, err := c.command("nix-lsp.evalSelectHost", "lap"); err != nil {
		t.Fatal(err)
	}
	c.hoverWith("host.nix", 1, 16, "Value in `lap`")
	c.handler.Close()

	c.sent = nil
	c.start(evalOn)
	c.hoverWith("host.nix", 1, 16, "Value in `lap`")
	if hints := c.messages("lap"); len(hints) != 0 {
		t.Errorf("the hint came again: %q", hints)
	}
}

func TestEvalHintWhenOff(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	hovers := func() int {
		n := 0
		for range 3 {
			if hover := requestHover(t, c.handler, c.uri("host.nix"), 1, 16); hover != nil && strings.Contains(hover.Contents.Value, "nixls.eval.enable") {
				n++
			}
		}
		return n
	}
	c.start(nil)
	c.handler.options.WantFile(optionsFile(t, `{"networking.hostName":{"loc":["networking","hostName"],"type":"string","description":"d","declarations":[]}}`))
	if n := hovers(); n != 1 {
		t.Errorf("%d hovers had the hint, want 1", n)
	}
	if n := len(c.messages("showMessage")); n != 0 {
		t.Errorf("%d popups", n)
	}
	c.handler.Close()
	c.start(nil)
	c.handler.options.WantFile(optionsFile(t, `{"networking.hostName":{"loc":["networking","hostName"],"type":"string","description":"d","declarations":[]}}`))
	if n := hovers(); n != 0 {
		t.Errorf("the hint came again %d times", n)
	}
	if len(c.log("")) > 0 {
		t.Error("nix ran")
	}
}

func optionsFile(t *testing.T, text string) string {
	path := filepath.Join(t.TempDir(), "options.json")
	writeFile(t, path, text)
	return path
}

const optionEntries = `[
{"name":"mine.enable","loc":["mine","enable"],"type":"boolean","description":"My own option.","declarations":["./mine.nix"],"readOnly":false},
{"name":"home-manager.users.<name>.programs.gitx.enable","loc":["home-manager","users","<name>","programs","gitx","enable"],"type":"boolean","description":"Git at home.","declarations":["modules/git.nix"],"readOnly":false}]`

func TestEvalOptionList(t *testing.T) {
	c := newEvalClient(t, map[string]string{
		"host.nix": "{\n  mine.enable = true;\n  mine.\n}\n",
		"home.nix": "{\n  programs.gitx.enable = true;\n  programs.\n}\n",
	})
	c.answer("children.json", `["mine","home-manager"]`)
	c.answer("list.json", optionEntries)
	c.start(evalOn)
	c.hoverWith("host.nix", 1, 9, "My own option.")
	c.hoverWith("home.nix", 1, 18, "Git at home.")
	path := func(name string) string { return filepath.Join(c.root, name) }
	if got, _ := c.handler.optionChildren(c.handler.optionViews(path("host.nix")), []string{"mine"}, "en"); len(got) != 1 || got[0].Name != "enable" {
		t.Errorf("the own options: %v", got)
	}
	if got, full := c.handler.optionChildren(c.handler.optionViews(path("home.nix")), []string{"programs"}, ""); len(got) != 1 || got[0].Name != "gitx" || len(full) != 4 {
		t.Errorf("the home-manager options: %v below %q", got, full)
	}
	if got := optionType(c.handler.optionViews(path("home.nix")), []string{"programs", "gitx", "enable"}); got != "boolean" {
		t.Errorf("the type is %q", got)
	}
	complete := func(name string, line, character int) string {
		params := fmt.Sprintf(`{"textDocument":{"uri":%q},"position":{"line":%d,"character":%d}}`, c.uri(name), line, character)
		result, err := c.handler.Handle(t.Context(), "textDocument/completion", json.RawMessage(params))
		if err != nil {
			t.Fatal(err)
		}
		list, _ := result.(*CompletionList)
		if list == nil || len(list.Items) != 1 {
			t.Fatalf("completion in %s: %+v", name, result)
		}
		item, err := json.Marshal(list.Items[0])
		if err != nil {
			t.Fatal(err)
		}
		result, err = c.handler.Handle(t.Context(), "completionItem/resolve", item)
		if err != nil {
			t.Fatal(err)
		}
		text, _ := json.Marshal(result)
		return string(text)
	}
	c.save("host.nix", "{\n  mine.\n}\n")
	if got := complete("host.nix", 1, 7); !strings.Contains(got, `"label":"enable"`) || !strings.Contains(got, "My own option.") {
		t.Errorf("completion of an own option: %s", got)
	}
	c.save("home.nix", "{\n  programs.gitx.\n}\n")
	if got := complete("home.nix", 1, 16); !strings.Contains(got, `"label":"enable"`) || !strings.Contains(got, "Git at home.") {
		t.Errorf("completion of a home-manager option: %s", got)
	}

	// The next start has the list from the cache.
	c.save("host.nix", "{\n  mine.enable = true;\n}\n")
	asked := len(c.log("ask list"))
	c.handler.Close()
	c.start(evalOn)
	c.hoverWith("host.nix", 1, 9, "My own option.")
	if again := len(c.log("ask list")); again != asked {
		t.Errorf("listed again: %d questions, then %d", asked, again)
	}
}

func TestEvalPreview(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", c.root, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git: %v %s", err, out)
		}
	}
	preview := func() string {
		t.Helper()
		result, err := c.command("nix-lsp.evalPreview")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(result["markdown"])
	}
	c.answer("packages.json", `[["git","2.1"],["vim","9"]]`)
	c.start(evalOn)
	if text := preview(); !strings.Contains(text, "2 packages") || !strings.Contains(text, "nothing to compare") {
		t.Errorf("the first preview is:\n%s", text)
	}
	c.answer("packages.json", `[["git","2.2"],["hello","1"],["hello","1"],["zlib",""]]`)
	c.save("host.nix", hostNix+"# more\n")
	c.handler.evalNow().engine.Refresh(t.Context())
	text := preview()
	for _, want := range []string{"previous evaluation", "git 2.1 → 2.2", "hello 1", "vim 9", "zlib", "2 added, 1 removed, 1 changed"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}

	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "x")
	writeFile(t, filepath.Join(c.root, "host.nix"), hostNix+"# even more\n")
	c.handler.evalNow().engine.Refresh(t.Context())
	c.answer("rev-hosts.json", `{"nixosConfigurations":["box"],"darwinConfigurations":[],"homeConfigurations":[]}`)
	c.answer("rev-packages.json", `[["git","1.0"],["hello","1"],["zlib",""]]`)
	text = preview()
	if !strings.Contains(text, "last commit") || !strings.Contains(text, "git 1.0 → 2.2") || !strings.Contains(text, "0 added, 0 removed, 1 changed") {
		t.Errorf("compared with the commit:\n%s", text)
	}
	if n := len(c.log("build")) + len(c.log("switch")); n != 0 {
		t.Error("it built or switched")
	}
}

func TestEvalConfigure(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(nil)
	if _, err := c.command("nix-lsp.evalConfigure", evalOn); err != nil {
		t.Fatal(err)
	}
	c.hoverWith("host.nix", 1, 16, "Value in `box`")
	c.answer("check.err", "error: undefined\n       at "+fakeStore+"/host.nix:2:3:")
	c.save("host.nix", hostNix+"\n")
	eventually(t, "the diagnostic", func() bool { return len(evalProblems(c, "host.nix")) == 1 })
	if _, err := c.command("nix-lsp.evalConfigure", map[string]any{"enable": true, "workspaceTrusted": false}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the diagnostic to go", func() bool { return len(evalProblems(c, "host.nix")) == 0 })
	ran := len(c.log(""))
	if hover := requestHover(t, c.handler, c.uri("host.nix"), 1, 16); hover != nil && strings.Contains(hover.Contents.Value, "Value in") {
		t.Error("a value after it was turned off")
	}
	c.save("host.nix", hostNix)
	time.Sleep(evalDebounce + 100*time.Millisecond)
	if n := len(c.log("")); n != ran {
		t.Error("nix ran after it was turned off")
	}
}

func TestEvalSaysWhenOutOfMemory(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.start(map[string]any{"enable": true, "workspaceTrusted": true, "memoryLimitMB": 256})
	eventually(t, "the hosts", func() bool { return len(c.log("ask hosts")) == 1 })
	c.answer("check.eat", "x")
	c.save("host.nix", hostNix+"\n")
	eventually(t, "the message", func() bool { return len(c.messages("256 MB")) > 0 })
	c.remove("check.eat")
	if text := c.messages("256 MB"); !strings.Contains(text[0], "memory") || !strings.Contains(text[0], "nixls.eval.memoryLimitMB") {
		t.Errorf("the message is %q", text)
	}
}

// Several saves in a row cause one evaluation.
func TestEvalDebouncesSaves(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.start(evalOn)
	eventually(t, "the hosts", func() bool { return len(c.log("ask hosts")) == 1 })
	for i := range 5 {
		c.save("host.nix", hostNix+strings.Repeat("\n", i+1))
	}
	eventually(t, "the check", func() bool { return len(c.log("ask check")) > 0 })
	time.Sleep(evalDebounce + 100*time.Millisecond)
	if n := len(c.log("ask check")); n != 1 {
		t.Errorf("%d checks", n)
	}
}

// Unsaved text is not what the value is about, so the hover says so. It also
// names a definition's own value when there are several.
func TestEvalHoverSaysWhatIsUnsaved(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("option-networking.hostName.json", hostNameOption)
	c.start(evalOn)
	openDocument(t, c.handler, c.uri("host.nix"), hostNix)
	if text := c.hoverWith("host.nix", 1, 16, "Value in"); strings.Contains(text, "not saved") {
		t.Errorf("nothing is unsaved:\n%s", text)
	}
	openDocument(t, c.handler, c.uri("host.nix"), hostNix+"# typing\n")
	c.hoverWith("host.nix", 1, 16, "not saved")
}

// Text from a configuration cannot become markup or a link of its own.
func TestEvalHoverEscapes(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("option-networking.hostName.json", `{"found":true,"loc":["networking","hostName"],"rest":[],"type":"string","description":"d","hasDefault":false,"prio":100,"set":true,"hasValue":true,
"value":"a\n`+"```"+`\n[x](command:evil)","definitions":[{"file":"`+fakeStore+`/a](command:evil)[.nix","prio":100,"value":"b"}],"declarations":[]}`)
	c.start(evalOn)
	text := c.hoverWith("host.nix", 1, 16, "Value in")
	if !strings.Contains(text, "````nix") {
		t.Errorf("the value can end its block:\n%s", text)
	}
	place := strings.ReplaceAll(text[strings.LastIndex(text, "Set in"):], `\]`, "")
	if strings.Contains(place, "](command:evil)") || strings.Count(place, "](") != 1 {
		t.Errorf("a file name makes a link:\n%s", text)
	}
}

// Closing while the option list is being made must not hang.
func TestEvalCloseWhileListing(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("children.wait", "x")
	c.start(evalOn)
	eventually(t, "the listing", func() bool {
		requestHover(t, c.handler, c.uri("host.nix"), 1, 16)
		return len(c.log("ask children")) > 0
	})
	done := make(chan struct{})
	go func() { c.handler.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close hangs")
	}
}

func TestSelectionEndsWhenClosedEarly(t *testing.T) {
	ev := &evaluation{ready: make(chan struct{})}
	ev.ctx, ev.cancel = context.WithCancel(context.Background())
	ev.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, _, err := ev.selection(ctx); err == nil || ctx.Err() != nil {
		t.Errorf("selection waited for a closed evaluation: %v", err)
	}
}

// With evaluation off the server holds and starts nothing for it.
func TestEvalOffCostsNothing(t *testing.T) {
	c := newEvalClient(t, nil)
	c.start(nil)
	settle(t, c.handler)
	if s := &c.handler.eval; s.current != nil || c.handler.evaluatedOptions() != nil {
		t.Error("there is an evaluation")
	}
	if files, _ := os.ReadDir(c.cache); len(files) > 0 {
		t.Errorf("it wrote %v", files)
	}
}

// Without Nix the editor offers to install it, or else shows why there are no
// values.
func TestEvalWithoutNix(t *testing.T) {
	if _, err := nixcmd.Find(); err == nil {
		// Find also looks outside the PATH, so this needs a machine without Nix.
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", t.TempDir())
		if _, err := nixcmd.Find(); err == nil {
			t.Skip("Nix is installed for all users")
		}
	}
	for _, offer := range []bool{true, false} {
		c := newEvalClient(t, nil)
		t.Setenv("PATH", t.TempDir())
		c.start(evalOn, "installNix", offer, "evalState", true)
		method := map[bool]string{true: "nixls/nixMissing", false: "window/showMessage"}[offer]
		eventually(t, method, func() bool { return len(c.messages(method+": nixls cannot evaluate this flake")) == 1 })
		if _, err := c.command("nix-lsp.evalHosts"); err == nil {
			t.Error("it lists configurations")
		}
		eventually(t, "the state", func() bool {
			return strings.HasPrefix(c.state(), `{"enabled":true,"selected":null,"running":false,"error":"`)
		})
	}
}

func TestEvalState(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("hosts.json", `{"nixosConfigurations":["box","lap"],"darwinConfigurations":[],"homeConfigurations":[]}`)
	reaches := func(want string) {
		t.Helper()
		eventually(t, "the state "+want+", only "+c.state(), func() bool { return c.state() == want })
	}
	const off = `{"enabled":false,"selected":null,"running":false,"error":null}`
	state := func(name string, running bool, problem string) string {
		return fmt.Sprintf(`{"enabled":true,"selected":{"kind":"nixosConfigurations","name":%q},"running":%t,"error":%s}`, name, running, problem)
	}
	c.answer("hosts.wait", "x")
	c.start(nil, "evalState", true)
	configure := func(settings map[string]any) {
		t.Helper()
		if _, err := c.command("nix-lsp.evalConfigure", settings); err != nil {
			t.Fatal(err)
		}
	}
	configure(evalOn)
	reaches(`{"enabled":true,"selected":null,"running":true,"error":null}`)
	c.remove("hosts.wait")
	reaches(state("box", false, "null"))

	c.answer("check.wait", "x")
	c.answer("check.err", "error: undefined\n       at "+fakeStore+"/host.nix:2:3:")
	c.save("host.nix", hostNix+"\n")
	reaches(state("box", true, "null"))
	c.remove("check.wait")
	reaches(state("box", false, `"undefined"`))

	c.answer("check.wait", "x")
	c.remove("check.err")
	if _, err := c.command("nix-lsp.evalSelectHost", "lap"); err != nil {
		t.Fatal(err)
	}
	reaches(state("lap", true, `"undefined"`))
	c.remove("check.wait")
	reaches(state("lap", false, "null"))

	configure(map[string]any{"enable": false, "workspaceTrusted": true})
	reaches(off)
	configure(map[string]any{"enable": false, "workspaceTrusted": true, "timeoutSeconds": 5})
	settle(t, c.handler)
	c.handler.Close()
	if c.states[0] == off {
		t.Error("it announced that nothing changed")
	}
	if once := slices.Compact(slices.Clone(c.states)); len(once) != len(c.states) {
		t.Errorf("the same state came twice in a row: %q", c.states)
	}
}

// Other editors do not know the notification.
func TestEvalStateNeedsAClientThatAsks(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	c.answer("check.err", "error: undefined\n       at "+fakeStore+"/host.nix:2:3:")
	c.start(evalOn)
	eventually(t, "the hosts", func() bool { return len(c.log("ask hosts")) == 1 })
	c.save("host.nix", hostNix+"\n")
	eventually(t, "the diagnostic", func() bool { return len(evalProblems(c, "host.nix")) == 1 })
	c.handler.Close()
	if len(c.states) > 0 {
		t.Errorf("it sent %q", c.states)
	}
}

// An update that a newer one replaced must not show its result.
func TestEvalReplacedUpdateShowsNothing(t *testing.T) {
	c := newEvalClient(t, nil)
	c.start(evalOn)
	ev := c.handler.evalNow()
	replaced, cancel := context.WithCancel(t.Context())
	cancel()
	ev.setProblem(replaced, &evalProblem{path: filepath.Join(c.root, "flake.nix"), err: &eval.Error{}})
	if c.handler.session.Snapshot().Eval != nil {
		t.Error("a replaced update changed the state")
	}
}

// Nix names files with symlinks resolved, and the client may not.
func TestEvalInLinkedWorkspace(t *testing.T) {
	c := newEvalClient(t, map[string]string{"host.nix": hostNix})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(c.root, link); err != nil {
		t.Skip(err)
	}
	c.root = link
	c.answer("option-networking.hostName.json", hostNameOption)
	c.answer("check.err", "error: undefined\n       at "+fakeStore+"/host.nix:2:3:")
	c.start(evalOn)
	c.hoverWith("host.nix", 1, 16, "[host.nix:2]("+c.uri("host.nix")+"#L2)")
	c.save("host.nix", hostNix)
	eventually(t, "the diagnostic", func() bool { return len(evalProblems(c, "host.nix")) == 1 })
}

// An error in a file that gets no diagnostics is still shown somewhere.
func TestEvalErrorOutsideTheNixFiles(t *testing.T) {
	c := newEvalClient(t, map[string]string{"data.json": "{\n"})
	c.answer("check.err", "error: bad JSON\n       at "+fakeStore+"/data.json:1:1:")
	c.start(evalOn)
	eventually(t, "the hosts", func() bool { return len(c.log("ask hosts")) == 1 })
	c.save("flake.nix", "{\n  outputs = _: {\n    nixosConfigurations.box = 2;\n  };\n}\n")
	eventually(t, "the diagnostic", func() bool {
		problems := evalProblems(c, "flake.nix")
		return len(problems) == 1 && problems[0].Range.Start.Line == 2
	})
}
