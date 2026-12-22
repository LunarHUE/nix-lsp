package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestServerInitializeShutdownExitFlow(t *testing.T) {
	input := strings.Join([]string{
		rawFrame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":123}}`),
		rawFrame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`),
		rawFrame(`{"jsonrpc":"2.0","id":2,"method":"shutdown"}`),
		rawFrame(`{"jsonrpc":"2.0","method":"exit"}`),
	}, "")

	var out bytes.Buffer
	err := NewServer(strings.NewReader(input), &out, LifecycleHandler{}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	responses := readAllMessages(t, &out)
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	byID := responsesByID(responses)
	initialize := byID["1"]
	if initialize == nil {
		t.Fatalf("missing initialize response: %#v", responses)
	}
	var init InitializeResult
	if err := json.Unmarshal(initialize.Result, &init); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if init.Capabilities.TextDocumentSync != 1 {
		t.Fatalf("TextDocumentSync = %d, want 1", init.Capabilities.TextDocumentSync)
	}

	shutdown := byID["2"]
	if shutdown == nil {
		t.Fatalf("missing shutdown response: %#v", responses)
	}
	if shutdown.Error != nil {
		t.Fatalf("shutdown error = %v", shutdown.Error)
	}
	if string(shutdown.Result) != "null" {
		t.Fatalf("shutdown result = %s, want null", shutdown.Result)
	}
}

func TestServerIgnoresUnknownNotifications(t *testing.T) {
	// $/setTrace is a notification the handler does not know; the spec says to
	// ignore it. It must not tear down the connection: the shutdown request
	// after it still gets a response and Run exits cleanly on exit.
	input := strings.Join([]string{
		rawFrame(initializeBody),
		rawFrame(`{"jsonrpc":"2.0","method":"$/setTrace","params":{"value":"off"}}`),
		rawFrame(`{"jsonrpc":"2.0","id":1,"method":"shutdown"}`),
		rawFrame(`{"jsonrpc":"2.0","method":"exit"}`),
	}, "")

	var out bytes.Buffer
	err := NewServer(strings.NewReader(input), &out, LifecycleHandler{}).Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	responses := readAllMessages(t, &out)
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2 (initialize and shutdown): %#v", len(responses), responses)
	}
	if responses[1].Error != nil {
		t.Fatalf("shutdown error = %v", responses[1].Error)
	}
}

func TestServerSurvivesNotificationHandlerError(t *testing.T) {
	// Notifications have no response channel, so a handler failure on one must
	// be dropped (logged), not returned from Run.
	s := startInitialized(t, methods{MethodTextDocumentDidChange: func(context.Context) (any, error) {
		return nil, io.ErrUnexpectedEOF
	}})
	s.send(notificationBody(MethodTextDocumentDidChange), shutdownBody, exitBody)
	s.wantReply(`"down"`, 0)
	s.wantExit(nil)
}

func TestServerUsesCanceledContextForHandlerResponse(t *testing.T) {
	input := rawFrame(`{"jsonrpc":"2.0","id":1,"method":"custom/test"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := NewServer(strings.NewReader(input), &out, HandlerFunc(func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		return nil, ctx.Err()
	})).Run(ctx)
	if err != context.Canceled {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestServerMapsHandlerCancellationToJSONRPCError(t *testing.T) {
	s := startInitialized(t, methods{"custom/test": func(context.Context) (any, error) {
		return nil, context.Canceled
	}})
	s.send(requestBody("1", "custom/test"))
	s.wantReply("1", errRequestCancel)
}

func TestServerCancelRequestCancelsInFlightHandler(t *testing.T) {
	s := startInitialized(t, methods{"custom/slow": func(ctx context.Context) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	s.send(requestBody("1", "custom/slow"), `{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":1}}`)
	s.wantReply("1", errRequestCancel)
	s.send(shutdownBody, exitBody)
	s.wantReply(`"down"`, 0)
	s.wantExit(nil)
}

func TestServerCapabilitiesSerializeFeatureProviders(t *testing.T) {
	caps := ServerCapabilities{
		TextDocumentSync:          1,
		DocumentSymbolProvider:    true,
		DefinitionProvider:        true,
		DocumentHighlightProvider: true,
		CodeActionProvider:        true,
		ExecuteCommandProvider:    &ExecuteCommandOptions{Commands: []string{"nix-lsp.gitAdd"}},
		CompletionProvider:        &CompletionOptions{TriggerCharacters: []string{"\""}},
	}
	data, err := json.Marshal(caps)
	if err != nil {
		t.Fatalf("Marshal error = %v", err)
	}
	for _, field := range []string{
		`"documentSymbolProvider":true`,
		`"definitionProvider":true`,
		`"documentHighlightProvider":true`,
		`"codeActionProvider":true`,
		`"executeCommandProvider":{"commands":["nix-lsp.gitAdd"]}`,
		`"completionProvider":{"triggerCharacters":["\""]}`,
	} {
		if !strings.Contains(string(data), field) {
			t.Errorf("capabilities JSON %s missing %s", data, field)
		}
	}

	var round ServerCapabilities
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatalf("Unmarshal error = %v", err)
	}
	// ExecuteCommandProvider and CompletionProvider are pointers, so compare them
	// separately then clear them before the value comparison of the rest.
	if round.ExecuteCommandProvider == nil || len(round.ExecuteCommandProvider.Commands) != 1 ||
		round.ExecuteCommandProvider.Commands[0] != "nix-lsp.gitAdd" {
		t.Fatalf("round-trip executeCommandProvider = %+v, want commands [nix-lsp.gitAdd]", round.ExecuteCommandProvider)
	}
	if round.CompletionProvider == nil || len(round.CompletionProvider.TriggerCharacters) != 1 ||
		round.CompletionProvider.TriggerCharacters[0] != "\"" {
		t.Fatalf("round-trip completionProvider = %+v, want triggerCharacters [\"]", round.CompletionProvider)
	}
	round.ExecuteCommandProvider = nil
	caps.ExecuteCommandProvider = nil
	round.CompletionProvider = nil
	caps.CompletionProvider = nil
	if round != caps {
		t.Fatalf("round-trip = %+v, want %+v", round, caps)
	}

	// Zero-value providers are omitted so a minimal handler advertises nothing
	// extra.
	empty, err := json.Marshal(ServerCapabilities{TextDocumentSync: 1})
	if err != nil {
		t.Fatalf("Marshal empty error = %v", err)
	}
	if strings.Contains(string(empty), "Provider") {
		t.Fatalf("empty capabilities JSON = %s, want no providers", empty)
	}
}

// arrivalHandler counts notifications. A request waits for the second one, then
// reports the count from when it arrived.
type arrivalHandler struct {
	LifecycleHandler
	count int // the read loop's
	more  chan struct{}
	seen  chan any
}

type arrivalKey struct{}

func (h *arrivalHandler) Arrive(ctx context.Context) context.Context {
	return context.WithValue(ctx, arrivalKey{}, h.count)
}

func (h *arrivalHandler) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "count":
		h.count++
		if h.count == 2 {
			close(h.more)
		}
		return nil, nil
	case "ask":
		<-h.more
		h.seen <- ctx.Value(arrivalKey{})
		return nil, nil
	}
	return h.LifecycleHandler.Handle(ctx, method, params)
}

func TestRequestsArriveInOrder(t *testing.T) {
	input := strings.Join([]string{
		rawFrame(initializeBody),
		rawFrame(`{"jsonrpc":"2.0","method":"count"}`),
		rawFrame(`{"jsonrpc":"2.0","id":1,"method":"ask"}`),
		rawFrame(`{"jsonrpc":"2.0","method":"count"}`),
		rawFrame(`{"jsonrpc":"2.0","id":2,"method":"shutdown"}`),
		rawFrame(`{"jsonrpc":"2.0","method":"exit"}`),
	}, "")
	h := &arrivalHandler{more: make(chan struct{}), seen: make(chan any, 1)}
	if err := NewServer(strings.NewReader(input), io.Discard, h).Run(context.Background()); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := <-h.seen; got != 1 {
		t.Fatalf("count at arrival = %v, want 1", got)
	}
}

func readAllMessages(t *testing.T, r io.Reader) []*Message {
	t.Helper()
	reader := NewReader(r)
	var messages []*Message
	for {
		msg, err := reader.ReadMessage()
		if err == io.EOF {
			return messages
		}
		if err != nil {
			t.Fatalf("ReadMessage() error = %v", err)
		}
		messages = append(messages, msg)
	}
}

func responsesByID(messages []*Message) map[string]*Message {
	byID := make(map[string]*Message, len(messages))
	for _, msg := range messages {
		byID[string(msg.ID)] = msg
	}
	return byID
}

func rawFrame(body string) string {
	return "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}
