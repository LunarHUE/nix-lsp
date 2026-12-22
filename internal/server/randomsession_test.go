package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"
	"weak"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd/nixcmdtest"
	"github.com/wesleybaldwin/nix-lsp/internal/testkit/lspcheck"
)

// step is one thing a client or the disk does. It is plain data and is read
// against the state at its turn, so a sequence stays valid without any of its
// steps. That is what lets a failing sequence shrink.
type step struct {
	kind       string
	file, text int
	at, to     uint32 // positions, scaled to the length of the text
	cancel     int    // 0 leaves a request alone, 1 cancels at once, 2 a little later
}

func (s step) String() string {
	name := playFiles[s.file]
	switch s.kind {
	case "open", "write", "replace", "edit", "bad edit":
		return fmt.Sprintf("%s %s %.40q %d-%d", s.kind, name, playTexts[s.text], s.at, s.to)
	case "requests":
		return fmt.Sprintf("%s %s %d-%d cancel %d", s.kind, name, s.at, s.to, s.cancel)
	}
	return fmt.Sprintf("%s %s %d", s.kind, name, s.text)
}

var playFiles = []string{"a.nix", "b.nix", "lib/default.nix", "flake.nix", "sub/c.nix", "../out.nix"}

var playTexts = []string{
	"{ }", brokenNix, "", "let unused = 1; in 2", "import ./b.nix", "[ (import ./lib) (import ./a.nix { q = 1; }) ]",
	"{ q, r ? 1 }: q + r", "import ../a.nix", "{ config, lib, pkgs, ... }:\n{\n  networking.firewal.enable = true;\n  x = pkgs.htoop;\n}\n",
	"{\n  inputs.a.url = \"github:a/a\";\n  outputs = { self, a, ... }: { packages.x86_64-linux.b = 1; };\n}\n",
	"let é = \"😀 ${a}\"; a = 1; in\n{ inherit é; c = a; s = ''\n  text 😀 ${é}\n''; }\n",
	"with builtins; [\n  map (x: x.y.\n  { a = ; b = [ 1 2 }", "a = 1;", " lib.", "😀", "}", "\n", "\"",
}

// playKinds holds each kind of step as often as it should come up.
var playKinds = strings.Split("open,open,open,edit,edit,edit,edit,replace,bad edit,save,close,close,write,write,delete,rename,lock,"+
	"settings,configure,requests,requests,requests,requests,workspace,flush,wait,wait,check", ",")

func randomSteps(seed uint64, n int) []step {
	rng := rand.New(rand.NewPCG(seed, 1))
	steps := make([]step, n)
	for i := range steps {
		steps[i] = step{
			kind: playKinds[rng.IntN(len(playKinds))], file: rng.IntN(len(playFiles)), text: rng.IntN(len(playTexts)),
			at: rng.Uint32(), to: rng.Uint32(), cancel: rng.IntN(3),
		}
	}
	return steps
}

// play is one session of a Handler and what its client knows.
type play struct {
	root, options, packages string
	client                  *playClient
	handler                 *Handler
	texts                   map[string]string // the open documents by path
	version                 int
	settings                map[string]any
	pending                 []any // events of the disk that the client has not sent
	requests                sync.WaitGroup
	opened                  []weak.Pointer[facts.File]

	mu     sync.Mutex
	failed string // the first failure
}

func (p *play) fail(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed == "" {
		p.failed = fmt.Sprintf(format, args...)
	}
}

func (p *play) failure() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failed
}

// playClient records what a client shows and checks each message.
type playClient struct {
	recorder
	fail   func(format string, args ...any)
	closed bool
}

func (c *playClient) Notify(ctx context.Context, method string, params any) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		c.fail("%s after Close", method)
	}
	body, err := json.Marshal(params)
	if err != nil {
		c.fail("%s: %v", method, err)
	}
	for _, problem := range lspcheck.Validate("", body, nil) {
		c.fail("%s %v", method, problem)
	}
	return c.recorder.Notify(ctx, method, params)
}

// messages returns what the client shows, in the form wantFresh compares.
func (c *playClient) messages() map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return (&client{shown: c.shown}).messages()
}

func (p *play) path(file int) string {
	return filepath.Join(p.root, filepath.FromSlash(playFiles[file]))
}

// start makes a handler for the files on disk.
func (p *play) start(t *testing.T) {
	p.client = &playClient{fail: p.fail}
	p.handler = NewHandler()
	// No program may run: a bubble's clock cannot wait for one.
	p.handler.nix.runner = &nixcmdtest.Runner{Reply: func(context.Context, nixcmd.Command) (string, error) {
		return "", errors.New("no nix here")
	}}
	p.handler.SetNotifier(p.client)
	p.send(t, lsp.MethodInitialize, map[string]any{
		"rootUri":               mustURI(t, p.root),
		"initializationOptions": map[string]any{"optionsPath": p.options, "packagesPath": p.packages},
		"capabilities": map[string]any{"workspace": map[string]any{
			"applyEdit": true, "workspaceEdit": map[string]any{"documentChanges": true},
		}},
	})
	p.send(t, lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{"settings": map[string]any{"nixls": p.settings}})
}

func (p *play) stop() {
	p.handler.Close()
	p.client.mu.Lock()
	p.client.closed = true
	p.client.mu.Unlock()
	synctest.Wait()
}

// send delivers a notification, as the read loop does.
func (p *play) send(t *testing.T, method string, params any) {
	if _, err := p.handler.Handle(context.Background(), method, mustJSON(t, params)); err != nil {
		p.fail("%s: %v", method, err)
	}
}

// set sends the text of a document and remembers it.
func (p *play) set(t *testing.T, path, method string, params map[string]any) {
	p.version++
	document := map[string]any{"uri": mustURI(t, path), "version": p.version}
	if method == lsp.MethodTextDocumentDidOpen {
		document["text"] = params["text"]
		params = map[string]any{}
	}
	params["textDocument"] = document
	p.send(t, method, params)
	doc := p.handler.session.Snapshot().Open[path]
	if doc == nil {
		p.fail("%s of %s left it closed", method, path)
		return
	}
	p.texts[path] = string(doc.File.Content())
	p.opened = append(p.opened, weak.Make(doc.File))
}

func (p *play) flush(t *testing.T) {
	if len(p.pending) > 0 {
		p.send(t, lsp.MethodWorkspaceDidChangeWatchedFiles, map[string]any{"changes": p.pending})
		p.pending = nil
	}
}

// event queues that the disk changed. Editors collect these for a while.
func (p *play) event(t *testing.T, path string, kind int) {
	p.pending = append(p.pending, map[string]any{"uri": mustURI(t, path), "type": kind})
}

func (p *play) do(t *testing.T, s step) {
	path := p.path(s.file)
	text, open := p.texts[path]
	inside := !strings.HasPrefix(playFiles[s.file], "..")
	switch s.kind {
	case "open":
		if !open {
			p.set(t, path, lsp.MethodTextDocumentDidOpen, map[string]any{"text": playTexts[s.text]})
		}
	case "replace":
		if open {
			p.set(t, path, lsp.MethodTextDocumentDidChange, map[string]any{"contentChanges": []any{whole(playTexts[s.text])}})
		}
	case "edit":
		if open {
			runes := []rune(text)
			start, end := int(s.at)%(len(runes)+1), int(s.to)%(len(runes)+1)
			start, end = min(start, end), max(start, end)
			if s.to%3 > 0 {
				end = start // most edits are typing
			}
			change := map[string]any{"text": playTexts[s.text], "range": map[string]any{
				"start": playPosition(runes[:start]), "end": playPosition(runes[:end]),
			}}
			p.set(t, path, lsp.MethodTextDocumentDidChange, map[string]any{"contentChanges": []any{change}})
			if want := string(runes[:start]) + playTexts[s.text] + string(runes[end:]); p.texts[path] != want {
				p.fail("after an edit the server has\n%q\nwant\n%q", p.texts[path], want)
			}
		}
	case "bad edit":
		// Positions past the end, the wrong way round or inside a surrogate pair.
		if open {
			change := ranged(int(s.at%5), int(s.at>>8%40), int(s.to%5), int(s.to>>8%40), playTexts[s.text])
			p.set(t, path, lsp.MethodTextDocumentDidChange, map[string]any{"contentChanges": []any{change}})
			if got := p.texts[path]; len(got) > len(text)+len(playTexts[s.text]) {
				p.fail("an edit with a bad range doubled text: %q became %q", text, got)
			}
		}
	case "save":
		if open && inside {
			p.write(t, path, text)
			p.send(t, lsp.MethodTextDocumentDidSave, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, path)}})
		}
	case "close":
		if open {
			delete(p.texts, path)
			p.send(t, lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, path)}})
		}
	case "write":
		if inside {
			p.write(t, path, playTexts[s.text])
		}
	case "delete":
		if inside && os.Remove(path) == nil {
			p.event(t, path, 3)
		}
	case "rename":
		target := p.path(s.text % len(playFiles))
		if inside && s.text%len(playFiles) != len(playFiles)-1 && target != path {
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if os.Rename(path, target) == nil {
				p.event(t, path, 3)
				p.event(t, target, 1)
			}
		}
	case "lock":
		lock := filepath.Join(p.root, "flake.lock")
		p.write(t, lock, []string{"", "{", `{"version":7,"root":"root","nodes":{"root":{"inputs":{}}}}`}[s.text%3])
	case "settings":
		p.settings["nixVersion"] = []string{"2.18", "2.31", "lix 2.93"}[s.text%3]
		p.send(t, lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{"settings": map[string]any{"nixls": p.settings}})
	case "configure":
		// A client without settings of its own sends this.
		p.send(t, lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{"settings": nil})
	case "requests":
		p.ask(t, s, path)
	case "workspace":
		p.request(t, s, "", lsp.MethodWorkspaceSymbol, map[string]any{"query": []string{"", "a", "nosuch"}[s.text%3]}, nil)
		p.send(t, lsp.MethodWindowWorkDoneProgressCancel, map[string]any{"token": "nixls-1"})
	case "flush":
		p.flush(t)
	case "wait":
		time.Sleep(time.Duration(s.at%300) * time.Millisecond)
	case "check":
		p.check(t, s)
	}
}

func (p *play) write(t *testing.T, path, text string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	p.event(t, path, 2)
}

// playPosition is the position after the text before, counted in UTF-16 units.
func playPosition(before []rune) map[string]int {
	line, character := 0, 0
	for _, r := range before {
		character += len(utf16.Encode([]rune{r}))
		if r == '\n' {
			line, character = line+1, 0
		}
	}
	return map[string]int{"line": line, "character": character}
}

// playPositionIn scales v to a position in text.
func playPositionIn(text string, v uint32) map[string]int {
	runes := []rune(text)
	return playPosition(runes[:int(v)%(len(runes)+1)])
}

// ask sends every kind of request about path at once.
func (p *play) ask(t *testing.T, s step, path string) {
	uri := mustURI(t, path)
	text, open := p.texts[path]
	if !open {
		data, _ := os.ReadFile(path) // a request about a file that is not there is fine
		text = string(data)
	}
	at := playPositionIn(text, s.at)
	for i, method := range append([]string{lsp.MethodTextDocumentSignatureHelp}, documentRequests...) {
		params := map[string]any{
			"textDocument": map[string]any{"uri": uri}, "position": at, "positions": []any{at}, "newName": "renamed",
			"range":   map[string]any{"start": at, "end": at},
			"context": map[string]any{"includeDeclaration": s.to%2 == 0},
		}
		request := s
		if s.cancel > 0 {
			request.cancel = (i + s.cancel) % 3 // some of them are cancelled
		}
		p.request(t, request, uri, method, params, func(answer any) {
			p.follow(t, uri, method, answer)
		})
	}
}

// follow does what an editor does with an answer: it asks for the details of a
// completion and runs the command of an action or lens.
func (p *play) follow(t *testing.T, uri, method string, answer any) {
	switch answer := answer.(type) {
	case CompletionList:
		if len(answer.Items) > 0 {
			p.request(t, step{}, uri, lsp.MethodCompletionItemResolve, answer.Items[len(answer.Items)/2], nil)
		}
	case []CodeAction:
		for _, action := range answer {
			if action.Command != nil {
				p.request(t, step{}, uri, lsp.MethodWorkspaceExecuteCommand,
					map[string]any{"command": action.Command.Command, "arguments": action.Command.Arguments}, nil)
			}
		}
	}
}

// request sends one request in the background, as the server does. It sees the
// state of now. then, if any, gets the answer.
func (p *play) request(t *testing.T, s step, uri, method string, params any, then func(answer any)) {
	handler, body := p.handler, mustJSON(t, params)
	ctx, cancel := context.WithCancel(handler.Arrive(context.Background()))
	docs := map[string][]byte{}
	for path, doc := range handler.session.Snapshot().Open {
		docs[mustURI(t, path)] = doc.File.Content()
	}
	p.requests.Go(func() {
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				p.fail("%s: panic: %v", method, r)
			}
		}()
		answer, err := handler.Handle(ctx, method, body)
		if err != nil {
			if !allowed(ctx, method, err) {
				p.fail("%s %s: error %v", method, body, err)
			}
			return
		}
		data, err := json.Marshal(answer)
		if err != nil {
			p.fail("%s: %v", method, err)
		}
		for _, problem := range lspcheck.Validate(uri, data, docs) {
			p.fail("%s %s: %v in %s", method, body, problem, data)
		}
		if then != nil {
			then(answer)
		}
	})
	switch s.cancel {
	case 1:
		cancel()
	case 2:
		p.requests.Go(func() {
			time.Sleep(time.Duration(s.at%5) * time.Millisecond)
			cancel()
		})
	}
}

// allowed reports whether a request may end with err: it was cancelled, or it
// asked for something that cannot be done.
func allowed(ctx context.Context, method string, err error) bool {
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return true
	}
	var refused *lsp.ResponseError
	return errors.As(err, &refused) && (refused.Code == errInvalidParams || refused.Code == errRequestFailed)
}

// check lets all work finish, and compares what the client shows with a new
// server on the same files, documents and settings.
func (p *play) check(t *testing.T, s step) {
	p.flush(t)
	quiet()
	p.requests.Wait()
	quiet()
	fresh := &play{root: p.root, options: p.options, packages: p.packages, settings: p.settings, texts: map[string]string{}}
	fresh.start(t)
	for path, text := range p.texts {
		fresh.set(t, path, lsp.MethodTextDocumentDidOpen, map[string]any{"text": text})
	}
	quiet()
	if got, want := p.client.messages(), fresh.client.messages(); !reflect.DeepEqual(got, want) {
		p.fail("the client shows\n%v\nwant, as a new server shows,\n%v", got, want)
	}
	// Answers must not depend on the past either.
	path := p.path(s.file)
	at := playPositionIn(p.texts[path], s.at)
	params := positionParams(t, mustURI(t, path), at["line"], at["character"])
	for _, method := range []string{
		lsp.MethodTextDocumentHover, lsp.MethodTextDocumentDefinition, lsp.MethodTextDocumentReferences,
		lsp.MethodTextDocumentCompletion, lsp.MethodTextDocumentDocumentSymbol, lsp.MethodTextDocumentCodeLens,
	} {
		got, gotErr := p.handler.Handle(context.Background(), method, params)
		want, wantErr := fresh.handler.Handle(context.Background(), method, params)
		if a, b := mustJSON(t, got), mustJSON(t, want); !bytes.Equal(a, b) || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
			p.fail("%s %s = %s, %v, but a new server answers %s, %v", method, params, a, gotErr, b, wantErr)
		}
	}
	fresh.stop()
	if failed := fresh.failure(); failed != "" {
		p.fail("a new server on the same files: %s", failed)
	}
}

// retained reports what a session still holds after every document is closed.
func (p *play) retained(t *testing.T) {
	for path := range p.texts {
		delete(p.texts, path)
		p.send(t, lsp.MethodTextDocumentDidClose, map[string]any{"textDocument": map[string]any{"uri": mustURI(t, path)}})
	}
	quiet()
	p.requests.Wait()
	if open := p.handler.session.Snapshot().Open; len(open) > 0 {
		p.fail("%d documents are open after all were closed", len(open))
	}
	if n := p.handler.session.Pending(); n > 0 {
		p.fail("%d files are pending in an idle session", n)
	}
	// The second collection frees what finalizers released after the first.
	runtime.GC()
	runtime.GC()
	kept := 0
	for _, file := range p.opened {
		if file.Value() != nil {
			kept++
		}
	}
	if kept > 0 {
		p.fail("%d of %d texts of closed documents are still in memory", kept, len(p.opened))
	}
	runtime.KeepAlive(p.handler)
}

// run plays steps in a new directory and returns the first failure.
func run(t *testing.T, steps []step, optionsPath, packagesPath string) (failed string) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// A task of the server that panics is only logged.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	synctest.Test(t, func(t *testing.T) {
		p := &play{
			root: root, options: optionsPath, packages: packagesPath, texts: map[string]string{},
			settings: map[string]any{"formatter": "nixls-test-no-such-program"},
		}
		p.start(t)
		for _, s := range steps {
			if p.failure() != "" {
				break
			}
			p.do(t, s)
		}
		if p.failure() == "" {
			p.check(t, step{})
			p.retained(t)
		}
		p.requests.Wait()
		p.stop()
		failed = p.failure()
	})
	if failed == "" && strings.Contains(logged.String(), "panic") {
		failed = logged.String()
	}
	return failed
}

// shrink drops steps as long as the rest still fails, first many at a time.
func shrink(steps []step, fails func([]step) bool) []step {
	const attempts = 200
	tries := 0
	for size := len(steps) / 2; size > 0; size /= 2 {
		for i := 0; i+size <= len(steps) && tries < attempts; {
			tries++
			if shorter := slices.Concat(steps[:i], steps[i+size:]); fails(shorter) {
				steps = shorter
			} else {
				i += size
			}
		}
	}
	return steps
}

func TestShrink(t *testing.T) {
	steps := make([]step, 60)
	for i := range steps {
		steps[i].text = i
	}
	got := shrink(steps, func(steps []step) bool {
		has := func(n int) bool { return slices.ContainsFunc(steps, func(s step) bool { return s.text == n }) }
		return has(7) && has(41)
	})
	if len(got) != 2 {
		t.Errorf("shrank to %d steps, want 2", len(got))
	}
}

// TestRandomSessions plays random sessions of a client. NIXLS_SESSION_SEEDS
// chooses the seeds: one, such as 17, or a range, such as 0-499.
func TestRandomSessions(t *testing.T) {
	first, last := uint64(0), uint64(49)
	if text := os.Getenv("NIXLS_SESSION_SEEDS"); text != "" {
		from, to, isRange := strings.Cut(text, "-")
		if !isRange {
			to = from
		}
		var err, err2 error
		first, err = strconv.ParseUint(from, 10, 64)
		last, err2 = strconv.ParseUint(to, 10, 64)
		if err != nil || err2 != nil || last < first {
			t.Fatalf("NIXLS_SESSION_SEEDS is %q, want a number or a range such as 0-499", text)
		}
	}
	optionsPath, packagesPath := optionsFixturePath(t), packagesFixturePath(t)
	for seed := first; seed <= last; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			// A goroutine that outlives its session panics, and then nothing but the
			// name of this test tells the seed.
			steps := randomSteps(seed, 60)
			failed := run(t, steps, optionsPath, packagesPath)
			if failed == "" {
				return
			}
			short := shrink(steps, func(steps []step) bool { return run(t, steps, optionsPath, packagesPath) != "" })
			if again := run(t, short, optionsPath, packagesPath); again != "" {
				failed = again
			}
			var list strings.Builder
			for _, s := range short {
				fmt.Fprintf(&list, "  %v\n", s)
			}
			t.Errorf("NIXLS_SESSION_SEEDS=%d fails after %d steps:\n%s%s", seed, len(short), &list, failed)
		})
	}
}
