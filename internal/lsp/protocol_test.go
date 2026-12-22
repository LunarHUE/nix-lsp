package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	initializeBody  = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{}}`
	initializedBody = `{"jsonrpc":"2.0","method":"initialized","params":{}}`
	shutdownBody    = `{"jsonrpc":"2.0","id":"down","method":"shutdown"}`
	exitBody        = `{"jsonrpc":"2.0","method":"exit"}`
)

func requestBody(id, method string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":%q}`, id, method)
}

func notificationBody(method string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":%q}`, method)
}

// methods answers the listed methods and returns a null result for the rest.
type methods map[string]func(ctx context.Context) (any, error)

func (m methods) Handle(ctx context.Context, method string, _ json.RawMessage) (any, error) {
	if fn := m[method]; fn != nil {
		return fn(ctx)
	}
	return nil, nil
}

// session runs a server over pipes. Every wait has a deadline.
type session struct {
	t      *testing.T
	in     *io.PipeWriter
	msgs   chan *Message
	runErr chan error
}

func startSession(t *testing.T, handler Handler) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &session{t: t, in: inW, msgs: make(chan *Message, 64), runErr: make(chan error, 1)}
	server := NewServer(inR, outW, handler)
	go func() {
		err := server.Run(context.Background())
		inR.Close()
		outW.Close()
		s.runErr <- err
	}()
	go func() {
		defer close(s.msgs)
		reader := NewReader(outR)
		for {
			body, err := reader.ReadFrame()
			if err != nil {
				return
			}
			// Not DecodeMessage: a client must accept error replies with id null.
			var msg Message
			if err := json.Unmarshal(body, &msg); err != nil {
				t.Errorf("server wrote %q: %v", body, err)
				return
			}
			msg.HasID = msg.ID != nil
			s.msgs <- &msg
		}
	}()
	t.Cleanup(func() {
		inW.Close()
		outR.Close()
	})
	return s
}

func startInitialized(t *testing.T, handler Handler) *session {
	t.Helper()
	s := startSession(t, handler)
	s.send(initializeBody)
	s.wantReply(`"init"`, 0)
	s.send(initializedBody)
	return s
}

func (s *session) send(bodies ...string) {
	s.t.Helper()
	for _, body := range bodies {
		if _, err := io.WriteString(s.in, rawFrame(body)); err != nil {
			s.t.Fatalf("send %s: %v", body, err)
		}
	}
}

func (s *session) next() *Message {
	s.t.Helper()
	select {
	case msg := <-s.msgs:
		if msg == nil {
			s.t.Fatal("server closed its output, want a message")
		}
		return msg
	case <-time.After(5 * time.Second):
		s.t.Fatal("no message from server")
	}
	return nil
}

// wantReply reads the next message and checks its id and error code. Code 0
// means a successful result.
func (s *session) wantReply(id string, code int) *Message {
	s.t.Helper()
	msg := s.next()
	got := 0
	if msg.Error != nil {
		got = msg.Error.Code
	}
	if msg.Method != "" || string(msg.ID) != id || got != code {
		s.t.Fatalf("got method %q id %s error %v, want a reply to id %s with code %d", msg.Method, msg.ID, msg.Error, id, code)
	}
	return msg
}

// wantExit waits for Run and checks that nothing else was written.
func (s *session) wantExit(want error) {
	s.t.Helper()
	select {
	case err := <-s.runErr:
		if !errors.Is(err, want) {
			s.t.Fatalf("Run() error = %v, want %v", err, want)
		}
	case <-time.After(5 * time.Second):
		s.t.Fatal("Run did not return")
	}
	for msg := range s.msgs {
		s.t.Errorf("unexpected message: method %q id %s error %v", msg.Method, msg.ID, msg.Error)
	}
}

func await(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// badBodies are complete frames that do not hold a usable message. Code 0 means
// the server drops the message without a reply.
var badBodies = []struct {
	body string
	id   string
	code int
}{
	{``, `null`, errParseError},
	{`{`, `null`, errParseError},
	{`not json`, `null`, errParseError},
	{`{"jsonrpc":"2.0","id":1,"method":"x"} trailing`, `null`, errParseError},
	{`null`, `null`, errInvalidRequest},
	{`42`, `null`, errInvalidRequest},
	{`[]`, `null`, errInvalidRequest},
	{`[{"jsonrpc":"2.0","id":1,"method":"x"}]`, `null`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":7,"method":5}`, `7`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":7,"method":null}`, `7`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":7,"method":""}`, `7`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":"a","method":"x","params":3}`, `"a"`, errInvalidRequest},
	{`{"jsonrpc":2,"id":7,"method":"x"}`, `7`, errInvalidRequest},
	{`{"id":7,"method":"x"}`, `7`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":{},"method":"x"}`, `null`, errInvalidRequest},
	{`{"jsonrpc":"2.0","id":true,"method":"x"}`, `null`, errInvalidRequest},
	{`{"jsonrpc":"2.0","method":"x","params":"p"}`, `null`, errInvalidRequest},
	{`{}`, ``, 0},
	{`{"jsonrpc":"2.0","id":[],"result":1}`, ``, 0},
	{`{"jsonrpc":"2.0","id":1,"error":"bad"}`, ``, 0},
	{`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}`, ``, 0},
}

func TestBadBodyGetsParseErrorAndContinues(t *testing.T) {
	for _, tc := range badBodies {
		t.Run(tc.body, func(t *testing.T) {
			s := startInitialized(t, methods{})
			s.send(tc.body)
			if tc.code != 0 {
				s.wantReply(tc.id, tc.code)
			}
			s.send(requestBody("99", "custom/ok"))
			s.wantReply("99", 0)
			s.send(shutdownBody, exitBody)
			s.wantReply(`"down"`, 0)
			s.wantExit(nil)
		})
	}
}

func TestRequestBeforeInitialize(t *testing.T) {
	calls := make(chan string, 8)
	s := startSession(t, HandlerFunc(func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		calls <- method
		return nil, nil
	}))
	s.send(notificationBody("custom/note"), requestBody("1", "custom/x"))
	s.wantReply("1", errServerNotInitialized)
	s.send(shutdownBody)
	s.wantReply(`"down"`, errServerNotInitialized)
	s.send(initializeBody)
	s.wantReply(`"init"`, 0)
	s.send(requestBody("2", "initialize"))
	s.wantReply("2", errInvalidRequest)
	s.send(requestBody("3", "custom/x"))
	s.wantReply("3", 0)
	s.send(shutdownBody, exitBody)
	s.wantReply(`"down"`, 0)
	s.wantExit(nil)
	close(calls)
	var got []string
	for method := range calls {
		got = append(got, method)
	}
	if want := []string{"initialize", "custom/x"}; !slices.Equal(got, want) {
		t.Fatalf("handler saw %v, want %v", got, want)
	}
}

func TestFailedInitializeCanBeRetried(t *testing.T) {
	attempt := 0
	s := startSession(t, methods{MethodInitialize: func(context.Context) (any, error) {
		attempt++
		switch attempt {
		case 1:
			return nil, errors.New("no")
		case 2:
			panic("boom")
		}
		return nil, nil
	}})
	s.send(requestBody("1", "initialize"))
	s.wantReply("1", errRequestFailed)
	s.send(requestBody("2", "initialize"))
	s.wantReply("2", errInternalError)
	s.send(requestBody("3", "custom/x"))
	s.wantReply("3", errServerNotInitialized)
	s.send(requestBody("4", "initialize"))
	s.wantReply("4", 0)
	s.send(requestBody("5", "custom/x"))
	s.wantReply("5", 0)
}

func TestRequestAfterShutdown(t *testing.T) {
	noted := make(chan struct{}, 1)
	s := startInitialized(t, methods{"custom/note": func(context.Context) (any, error) {
		noted <- struct{}{}
		return nil, nil
	}})
	s.send(shutdownBody)
	if msg := s.wantReply(`"down"`, 0); string(msg.Result) != "null" {
		t.Fatalf("shutdown result = %s, want null", msg.Result)
	}
	s.send(notificationBody("custom/note"), requestBody("1", "custom/x"))
	s.wantReply("1", errInvalidRequest)
	s.send(requestBody("2", "shutdown"))
	s.wantReply("2", errInvalidRequest)
	s.send(requestBody("3", "initialize"))
	s.wantReply("3", errInvalidRequest)
	s.send(exitBody)
	s.wantExit(nil)
	if len(noted) != 0 {
		t.Fatal("notification after shutdown reached the handler")
	}
}

func TestExitWithoutShutdown(t *testing.T) {
	t.Run("uninitialized", func(t *testing.T) {
		s := startSession(t, methods{})
		s.send(exitBody)
		s.wantExit(ErrExitWithoutShutdown)
	})
	t.Run("running", func(t *testing.T) {
		s := startInitialized(t, methods{})
		s.send(exitBody)
		s.wantExit(ErrExitWithoutShutdown)
	})
}

func TestTruncatedHeaderIsNotEOF(t *testing.T) {
	for _, input := range []string{"C", "Content-Length: 5", "Content-Length: 5\r\n", "Content-Length: 5\r\n\r"} {
		_, err := NewReader(strings.NewReader(input)).ReadFrame()
		if err == io.EOF || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("ReadFrame(%q) error = %v, want wrapped io.ErrUnexpectedEOF", input, err)
		}
	}
	s := startInitialized(t, methods{})
	if _, err := io.WriteString(s.in, "Content-Length: 5\r\n"); err != nil {
		t.Fatal(err)
	}
	s.in.Close()
	s.wantExit(io.ErrUnexpectedEOF)
}

func TestTruncatedBodyIsNotEOF(t *testing.T) {
	for _, body := range []string{"", "{}"} {
		_, err := NewReader(strings.NewReader("Content-Length: 5\r\n\r\n" + body)).ReadFrame()
		if err == io.EOF || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("body %q: error = %v, want wrapped io.ErrUnexpectedEOF", body, err)
		}
	}
}

func TestOversizeLengthRejected(t *testing.T) {
	for _, value := range []string{
		"67108865", "9223372036854775807", "9223372036854775808", "99999999999999999999999999",
		"-1", "+5", "0x10", "1_0", "5 5", "5.0", "",
	} {
		_, err := NewReader(strings.NewReader("Content-Length: " + value + "\r\n\r\nhello")).ReadFrame()
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Content-Length %q: error = %v, want a length error", value, err)
		}
	}
}

func TestHeaderLineLimit(t *testing.T) {
	// The reader is endless, so only the limit can stop the read.
	endless := io.MultiReader(strings.NewReader("X-Pad: "), endlessReader{})
	_, err := NewReader(io.LimitReader(endless, 1<<20)).ReadFrame()
	if !errors.Is(err, errHeaderTooLong) {
		t.Fatalf("error = %v, want %v", err, errHeaderTooLong)
	}
}

type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestHugeLengthDoesNotAllocate(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := NewReader(strings.NewReader("Content-Length: 67108864\r\n\r\nhello")).ReadFrame()
	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("error = %v, want io.ErrUnexpectedEOF", err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("allocated %d bytes for a 5-byte body", grew)
	}
}

func TestPanicBecomesInternalError(t *testing.T) {
	s := startInitialized(t, methods{"custom/panic": func(context.Context) (any, error) { panic("boom") }})
	s.send(requestBody("1", "custom/panic"))
	if msg := s.wantReply("1", errInternalError); msg.Error.Message != "internal error" {
		t.Fatalf("message = %q, want %q", msg.Error.Message, "internal error")
	}
	s.send(requestBody("2", "custom/ok"))
	s.wantReply("2", 0)
}

func TestNotificationPanicSurvives(t *testing.T) {
	s := startInitialized(t, methods{"custom/panic": func(context.Context) (any, error) { panic("boom") }})
	s.send(notificationBody("custom/panic"), requestBody("2", "custom/ok"))
	s.wantReply("2", 0)
}

type panicMarshaler struct{}

func (panicMarshaler) MarshalJSON() ([]byte, error) { panic("boom") }

func TestUnencodableResultReplies(t *testing.T) {
	s := startInitialized(t, methods{
		"custom/chan":  func(context.Context) (any, error) { return make(chan int), nil },
		"custom/panic": func(context.Context) (any, error) { return panicMarshaler{}, nil },
		"custom/data": func(context.Context) (any, error) {
			return nil, &ResponseError{Code: 1, Data: json.RawMessage("{")}
		},
	})
	for i, method := range []string{"custom/chan", "custom/panic", "custom/data"} {
		id := fmt.Sprint(i)
		s.send(requestBody(id, method))
		s.wantReply(id, errInternalError)
	}
}

func TestCancelledRepliesCancelled(t *testing.T) {
	started := make(chan struct{})
	s := startInitialized(t, methods{"custom/slow": func(ctx context.Context) (any, error) {
		close(started)
		<-ctx.Done()
		return "ignored cancellation", nil
	}})
	s.send(requestBody("1", "custom/slow"))
	await(t, "handler start", started)
	s.send(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":1}}`)
	s.wantReply("1", errRequestCancel)
}

func TestDuplicateInFlightID(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s := startInitialized(t, methods{"custom/slow": func(ctx context.Context) (any, error) {
		close(started)
		select {
		case <-release:
			return "first", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}})
	s.send(requestBody("1", "custom/slow"))
	await(t, "handler start", started)
	s.send(requestBody("1", "custom/ok"))
	s.wantReply("1", errInvalidRequest)
	s.send(requestBody(`"1"`, "custom/ok"))
	s.wantReply(`"1"`, 0)
	close(release)
	if msg := s.wantReply("1", 0); string(msg.Result) != `"first"` {
		t.Fatalf("result = %s, want the first request's result", msg.Result)
	}
	// The id is free again as soon as its reply is out.
	s.send(requestBody("1", "custom/ok"))
	s.wantReply("1", 0)
}

func TestIDKey(t *testing.T) {
	same := [][2]string{{`1`, `1`}, {`1`, `1.0`}, {`1`, `1e0`}, {`"a"`, `"\u0061"`}}
	different := [][2]string{{`1`, `"1"`}, {`null`, `"null"`}, {`1`, `2`}, {`9007199254740993000000`, `9007199254740992000000`}}
	for _, pair := range same {
		if idKey(json.RawMessage(pair[0])) != idKey(json.RawMessage(pair[1])) {
			t.Errorf("%s and %s have different keys", pair[0], pair[1])
		}
	}
	for _, pair := range different {
		if idKey(json.RawMessage(pair[0])) == idKey(json.RawMessage(pair[1])) {
			t.Errorf("%s and %s share a key", pair[0], pair[1])
		}
	}
}

func TestEOFCancelsRequests(t *testing.T) {
	started := make(chan struct{})
	s := startInitialized(t, methods{"custom/slow": func(ctx context.Context) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	s.send(requestBody("1", "custom/slow"))
	await(t, "handler start", started)
	s.in.Close()
	s.wantReply("1", errRequestCancel)
	s.wantExit(nil)
}

func TestExitWaitsAtMostTwoSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := startInitialized(t, methods{"custom/stuck": func(context.Context) (any, error) {
			<-release
			return nil, nil
		}})
		s.send(requestBody("1", "custom/stuck"), shutdownBody)
		s.wantReply(`"down"`, 0)
		start := time.Now()
		s.send(exitBody)
		s.wantExit(nil)
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("Run took %v to return, want 2s", waited)
		}
		close(release)
	})
}

// eagerHandler talks to the client from goroutines started inside initialize.
type eagerHandler struct {
	server *Server
	sent   chan error
}

func (h *eagerHandler) Handle(_ context.Context, method string, _ json.RawMessage) (any, error) {
	if method == MethodInitialize {
		go func() { h.sent <- h.server.Notify(context.Background(), "custom/early", nil) }()
		go func() { h.sent <- h.server.Call(context.Background(), "custom/earlyCall", nil, nil) }()
		// Returns once both goroutines are blocked, so they really are early.
		synctest.Wait()
	}
	return nil, nil
}

func (h *eagerHandler) SetNotifier(n Notifier) { h.server = n.(*Server) }

func TestNoServerMessageBeforeInitializeResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &eagerHandler{sent: make(chan error, 2)}
		s := startSession(t, h)
		s.send(initializeBody)
		s.wantReply(`"init"`, 0)
		for range 2 {
			if msg := s.next(); msg.IsRequest() {
				s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":null}`, msg.ID))
			} else if msg.Method != "custom/early" {
				t.Fatalf("got %q, want the early notification", msg.Method)
			}
		}
		for range 2 {
			if err := <-h.sent; err != nil {
				t.Errorf("early send error = %v", err)
			}
		}
	})
}

func TestEarlySendUnblocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inR, inW := io.Pipe()
		server := NewServer(inR, io.Discard, methods{})
		run := make(chan error, 1)
		go func() { run <- server.Run(context.Background()) }()

		ctx, cancel := context.WithCancel(context.Background())
		errs := make(chan error, 2)
		send := func(ctx context.Context) {
			go func() { errs <- server.Notify(ctx, "x", nil) }()
			go func() { errs <- server.Call(ctx, "x", nil, nil) }()
		}
		send(ctx)
		synctest.Wait()
		cancel()
		for range 2 {
			if err := <-errs; !errors.Is(err, context.Canceled) {
				t.Errorf("after cancel: error = %v, want context.Canceled", err)
			}
		}
		send(context.Background())
		synctest.Wait()
		inW.Close()
		for range 2 {
			if err := <-errs; !errors.Is(err, errConnectionClosed) {
				t.Errorf("after close: error = %v, want %v", err, errConnectionClosed)
			}
		}
		if err := <-run; err != nil {
			t.Errorf("Run() error = %v", err)
		}
	})
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriteFailureStopsServer(t *testing.T) {
	broken := errors.New("broken pipe")
	inR, inW := io.Pipe()
	defer inW.Close()
	run := make(chan error, 1)
	go func() { run <- NewServer(inR, failingWriter{broken}, methods{}).Run(context.Background()) }()
	// Input stays open, so only the failed write can end Run.
	if _, err := io.WriteString(inW, rawFrame(initializeBody)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-run:
		if !errors.Is(err, broken) {
			t.Fatalf("Run() error = %v, want %v", err, broken)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after a write failure")
	}
}

func TestSchedulerSurvivesPanic(t *testing.T) {
	scheduler := NewScheduler(4)
	scheduler.Start(context.Background(), 1)
	defer scheduler.Stop()
	result := <-scheduler.Submit(context.Background(), LaneInteractive, func(context.Context) error { panic("boom") })
	if result.Err == nil {
		t.Error("panicking task reported no error")
	}
	mustResult(t, scheduler.Submit(context.Background(), LaneInteractive, func(context.Context) error { return nil }))
}

func FuzzReadFrame(f *testing.F) {
	for _, tc := range badBodies {
		f.Add([]byte(rawFrame(tc.body)))
	}
	f.Add([]byte("Content-Length: 67108864\r\n\r\nx"))
	f.Add([]byte("Content-Length: 99999999999999999999\r\n\r\n"))
	f.Add([]byte("Content-Length: 5\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		reader := NewReader(strings.NewReader(string(data)))
		total := 0
		for {
			body, err := reader.ReadFrame()
			if err != nil {
				break
			}
			total += len(body)
			if cap(body) > 4*len(data)+4096 {
				t.Fatalf("body capacity %d for %d input bytes", cap(body), len(data))
			}
		}
		if total > len(data) {
			t.Fatalf("read %d body bytes from %d input bytes", total, len(data))
		}
	})
}

func FuzzDecode(f *testing.F) {
	for _, tc := range badBodies {
		f.Add([]byte(tc.body))
	}
	f.Add([]byte(initializeBody))
	f.Fuzz(func(t *testing.T, body []byte) {
		reader := NewReader(strings.NewReader(rawFrame(string(body)) + rawFrame(initializeBody)))
		first, err := reader.ReadFrame()
		if err != nil {
			t.Fatalf("frame around a bad body: %v", err)
		}
		msg, err := DecodeMessage(first)
		if (msg == nil) == (err == nil) {
			t.Fatalf("DecodeMessage = %v, %v, want exactly one", msg, err)
		}
		if err != nil {
			var bad *DecodeError
			if !errors.As(err, &bad) || !json.Valid(bad.ID) {
				t.Fatalf("error = %#v, want a *DecodeError with a valid id", err)
			}
		} else if msg.HasID {
			idKey(msg.ID)
		}
		next, err := reader.ReadMessage()
		if err != nil || next.Method != MethodInitialize {
			t.Fatalf("next message = %v, %v, want initialize", next, err)
		}
	})
}
