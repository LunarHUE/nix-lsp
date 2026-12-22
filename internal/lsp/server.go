package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// ErrExitWithoutShutdown is returned by Run when the client sends exit without
// a prior shutdown request. The process must then exit with code 1.
var ErrExitWithoutShutdown = errors.New("lsp: exit without shutdown")

// errConnectionClosed is returned by Call and Notify once the connection has
// ended.
var errConnectionClosed = errors.New("lsp: connection closed")

const (
	errParseError           = -32700
	errInvalidRequest       = -32600
	errMethodNotFound       = -32601
	errInternalError        = -32603
	errServerNotInitialized = -32002
	errRequestFailed        = -32803
	errRequestCancel        = -32800
)

// drainTimeout is how long Run waits for cancelled requests before it returns.
const drainTimeout = 2 * time.Second

type Handler interface {
	Handle(ctx context.Context, method string, params json.RawMessage) (any, error)
}

// Notifier sends server-to-client JSON-RPC notifications.
type Notifier interface {
	Notify(ctx context.Context, method string, params any) error
}

// NotificationHandler is implemented by handlers that need to publish
// server-to-client notifications.
type NotificationHandler interface {
	SetNotifier(Notifier)
}

// Caller makes server-to-client JSON-RPC requests and waits for the response.
type Caller interface {
	Call(ctx context.Context, method string, params any, result any) error
}

// CallerHandler is implemented by handlers that need to make server-to-client
// requests.
type CallerHandler interface {
	SetCaller(Caller)
}

// ArrivalHandler is implemented by handlers that answer a request from the state
// it arrived in. The read loop calls Arrive for each request, before it reads the
// next message, and passes the returned context to Handle. It must not block.
type ArrivalHandler interface {
	Arrive(ctx context.Context) context.Context
}

type HandlerFunc func(ctx context.Context, method string, params json.RawMessage) (any, error)

func (f HandlerFunc) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return f(ctx, method, params)
}

type state int

const (
	stateUninitialized state = iota
	stateRunning
	stateShutdown
)

type Server struct {
	reader  *Reader
	writer  *Writer
	handler Handler

	state    state // owned by the read loop
	inflight sync.WaitGroup

	ready     chan struct{} // closed once the initialize response is written
	done      chan struct{} // closed when the connection ends
	closeOnce sync.Once
	closeErr  error // the write failure that ended the connection; read after done

	callSeq  atomic.Uint64
	mu       sync.Mutex
	requests map[string]context.CancelFunc
	pending  map[string]chan *Message
}

func NewServer(in io.Reader, out io.Writer, handler Handler) *Server {
	if handler == nil {
		handler = LifecycleHandler{}
	}
	server := &Server{
		reader:   NewReader(in),
		writer:   NewWriter(out),
		handler:  handler,
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		requests: make(map[string]context.CancelFunc),
		pending:  make(map[string]chan *Message),
	}
	if notificationHandler, ok := handler.(NotificationHandler); ok {
		notificationHandler.SetNotifier(server)
	}
	if callerHandler, ok := handler.(CallerHandler); ok {
		callerHandler.SetCaller(server)
	}
	return server
}

// Call sends a server-to-client request and waits for its response. It returns
// the response error as a *ResponseError, ctx.Err() on cancellation, or an
// error if the connection closes before a response arrives. Like Notify, it
// blocks until the initialize response is written.
func (s *Server) Call(ctx context.Context, method string, params any, result any) error {
	if err := s.awaitReady(ctx); err != nil {
		return err
	}

	id := json.RawMessage(fmt.Sprintf(`"nixls-%d"`, s.callSeq.Add(1)))
	key := idKey(id)
	ch := make(chan *Message, 1)
	s.mu.Lock()
	s.pending[key] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
	}()

	if err := s.send(newRequest(id, method, params)); err != nil {
		return err
	}

	var msg *Message
	select {
	case msg = <-ch:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		// The response may have arrived just before the connection ended.
		select {
		case msg = <-ch:
		default:
			return errConnectionClosed
		}
	}
	if msg.Error != nil {
		return msg.Error
	}
	if result != nil && len(msg.Result) > 0 {
		return json.Unmarshal(msg.Result, result)
	}
	return nil
}

// Notify sends a server-to-client notification. It blocks until the initialize
// response is written, so a handler must not wait for it inside initialize.
func (s *Server) Notify(ctx context.Context, method string, params any) error {
	if err := s.awaitReady(ctx); err != nil {
		return err
	}
	return s.send(newNotification(method, params))
}

func (s *Server) awaitReady(ctx context.Context) error {
	select {
	case <-s.ready:
	case <-s.done:
	case <-ctx.Done():
	}
	// Several may be ready at once; an ended context or connection wins.
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.done:
		return errConnectionClosed
	default:
		return nil
	}
}

// Run serves the connection until exit, the end of the input, a framing or
// write error, or cancellation of ctx. It then cancels in-flight requests and
// gives them drainTimeout to finish.
func (s *Server) Run(ctx context.Context) error {
	err := s.readLoop(ctx)
	s.close(nil)
	s.mu.Lock()
	for _, cancel := range s.requests {
		cancel()
	}
	s.mu.Unlock()

	idle := make(chan struct{})
	go func() {
		s.inflight.Wait()
		close(idle)
	}()
	select {
	case <-idle:
	case <-time.After(drainTimeout):
		logf("requests still running %v after exit", drainTimeout)
	}
	return err
}

func (s *Server) readLoop(ctx context.Context) error {
	for {
		body, err := s.nextFrame(ctx)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		msg, err := DecodeMessage(body)
		var bad *DecodeError
		switch {
		case errors.As(err, &bad) && bad.Code == 0:
			logf("dropped message: %v", err)
		case bad != nil:
			s.reject(bad.ID, bad.Code, bad.Message)
		case msg.IsResponse():
			s.routeResponse(msg)
		case msg.IsRequest():
			s.handleRequest(ctx, msg)
		case msg.Method == MethodExit:
			if s.state != stateShutdown {
				return ErrExitWithoutShutdown
			}
			return nil
		case s.state == stateRunning:
			s.handleNotification(ctx, msg)
		}
	}
}

// nextFrame reads in a goroutine so that a failed write or a cancelled ctx can
// end the loop while the client is silent. In that case the goroutine stays
// blocked until the input closes.
func (s *Server) nextFrame(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, s.closeErr
	default:
	}

	type frame struct {
		body []byte
		err  error
	}
	ch := make(chan frame, 1)
	go func() {
		body, err := s.reader.ReadFrame()
		ch <- frame{body, err}
	}()
	select {
	case f := <-ch:
		return f.body, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, s.closeErr
	}
}

func (s *Server) handleRequest(ctx context.Context, msg *Message) {
	switch {
	case s.state == stateShutdown:
		s.reject(msg.ID, errInvalidRequest, "server is shutting down")
	case s.state == stateUninitialized && msg.Method != MethodInitialize:
		s.reject(msg.ID, errServerNotInitialized, "server not initialized")
	case s.state == stateUninitialized:
		err := s.respond(ctx, msg.ID, func() (any, error) {
			return s.handler.Handle(ctx, msg.Method, msg.Params)
		})
		if err == nil {
			s.state = stateRunning
			close(s.ready)
		}
	case msg.Method == MethodInitialize:
		s.reject(msg.ID, errInvalidRequest, "server already initialized")
	default:
		s.startRequest(ctx, msg)
	}
}

func (s *Server) startRequest(ctx context.Context, msg *Message) {
	key := idKey(msg.ID)
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	_, duplicate := s.requests[key]
	if !duplicate && msg.Method != MethodShutdown {
		s.requests[key] = cancel
	}
	s.mu.Unlock()

	if duplicate {
		cancel()
		s.reject(msg.ID, errInvalidRequest, "request id is already in use")
		return
	}
	if msg.Method == MethodShutdown {
		defer cancel()
		s.state = stateShutdown
		_ = s.respond(ctx, msg.ID, func() (any, error) { return nil, nil })
		return
	}

	if handler, ok := s.handler.(ArrivalHandler); ok {
		ctx = handler.Arrive(ctx)
	}
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		defer cancel()
		_ = s.respond(ctx, msg.ID, func() (any, error) {
			// Free the id before the reply is written: the client may reuse it
			// as soon as it reads the reply.
			defer func() {
				s.mu.Lock()
				delete(s.requests, key)
				s.mu.Unlock()
			}()
			return s.handler.Handle(ctx, msg.Method, msg.Params)
		})
	}()
}

func (s *Server) reject(id json.RawMessage, code int, message string) {
	_ = s.respond(context.Background(), id, func() (any, error) {
		return nil, &ResponseError{Code: code, Message: message}
	})
}

// respond runs fn and writes the one response for id. Every response goes
// through here. It returns nil only if a successful result was written.
func (s *Server) respond(ctx context.Context, id json.RawMessage, fn func() (any, error)) error {
	var body []byte
	err := protect("request handler", func() error {
		result, err := fn()
		if err != nil {
			return err
		}
		body, err = json.Marshal(newResultResponse(id, result))
		if err != nil {
			return &ResponseError{Code: errInternalError, Message: "encode result: " + err.Error()}
		}
		return nil
	})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		var encodeErr error
		if body, encodeErr = json.Marshal(errorResponseFor(id, err)); encodeErr != nil {
			// The handler's error data was not valid JSON.
			body, _ = json.Marshal(newErrorResponse(id, errInternalError, "internal error"))
		}
	}
	if writeErr := s.write(body); writeErr != nil {
		return writeErr
	}
	return err
}

func (s *Server) send(msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode json-rpc message: %w", err)
	}
	return s.write(body)
}

// write ends the connection if it fails, because the client may have received
// part of a frame.
func (s *Server) write(body []byte) error {
	err := s.writer.WriteFrame(body)
	if err != nil {
		s.close(err)
	}
	return err
}

func (s *Server) close(err error) {
	s.closeOnce.Do(func() {
		s.closeErr = err
		close(s.done)
	})
}

// handleNotification runs a notification on the read loop. Notifications have
// no response, so a handler failure is only logged. Unknown methods (e.g.
// $/setTrace, which the spec says to ignore) are dropped silently.
func (s *Server) handleNotification(ctx context.Context, msg *Message) {
	switch msg.Method {
	case MethodInitialized:
		return
	case MethodCancelRequest:
		s.cancelRequest(msg.Params)
		return
	}
	err := protect("notification "+msg.Method, func() error {
		_, err := s.handler.Handle(ctx, msg.Method, msg.Params)
		return err
	})
	var rpcErr *ResponseError
	if err != nil && (!errors.As(err, &rpcErr) || rpcErr.Code != errMethodNotFound) {
		logf("notification %s: %v", msg.Method, err)
	}
}

func (s *Server) cancelRequest(params json.RawMessage) {
	var decoded struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(params, &decoded); err != nil {
		logf("notification $/cancelRequest: decode params: %v", err)
		return
	}

	s.mu.Lock()
	cancel := s.requests[idKey(decoded.ID)]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// routeResponse delivers a client response to the matching pending Call.
// Unknown IDs are dropped silently.
func (s *Server) routeResponse(msg *Message) {
	key := idKey(msg.ID)
	s.mu.Lock()
	ch := s.pending[key]
	delete(s.pending, key)
	s.mu.Unlock()
	if ch != nil {
		ch <- msg
	}
}

// protect runs fn and turns a panic into an internal error, logging the stack.
func protect(what string, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logf("panic in %s: %v\n%s", what, r, debug.Stack())
			err = &ResponseError{Code: errInternalError, Message: "internal error"}
		}
	}()
	return fn()
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "lsp: "+format+"\n", args...)
}

func errorResponseFor(id json.RawMessage, err error) responseMessage {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return newErrorResponse(id, errRequestCancel, "request canceled")
	}

	var cancelErr *CancelError
	if errors.As(err, &cancelErr) {
		return newErrorResponse(id, errRequestCancel, cancelErr.Error())
	}

	var rpcErr *ResponseError
	if errors.As(err, &rpcErr) {
		return responseMessage{JSONRPC: jsonrpcVersion, ID: id, Error: rpcErr}
	}

	return newErrorResponse(id, errRequestFailed, err.Error())
}

type LifecycleHandler struct{}

func (LifecycleHandler) Handle(_ context.Context, method string, _ json.RawMessage) (any, error) {
	switch method {
	case MethodInitialize:
		return InitializeResult{
			Capabilities: ServerCapabilities{
				TextDocumentSync: 1,
			},
			ServerInfo: &ServerInfo{
				Name: "nix-lsp",
			},
		}, nil
	default:
		return nil, &ResponseError{Code: errMethodNotFound, Message: fmt.Sprintf("method not found: %s", method)}
	}
}

type InitializeResult struct {
	Capabilities ServerCapabilities `json:"capabilities"`
	ServerInfo   *ServerInfo        `json:"serverInfo,omitempty"`
}

type ServerCapabilities struct {
	TextDocumentSync          int                    `json:"textDocumentSync,omitempty"`
	DocumentSymbolProvider    bool                   `json:"documentSymbolProvider,omitempty"`
	DefinitionProvider        bool                   `json:"definitionProvider,omitempty"`
	HoverProvider             bool                   `json:"hoverProvider,omitempty"`
	DocumentHighlightProvider bool                   `json:"documentHighlightProvider,omitempty"`
	ReferencesProvider        bool                   `json:"referencesProvider,omitempty"`
	FoldingRangeProvider      bool                   `json:"foldingRangeProvider,omitempty"`
	WorkspaceSymbolProvider   bool                   `json:"workspaceSymbolProvider,omitempty"`
	CodeActionProvider        bool                   `json:"codeActionProvider,omitempty"`
	CodeLensProvider          *CodeLensOptions       `json:"codeLensProvider,omitempty"`
	InlayHintProvider         bool                   `json:"inlayHintProvider,omitempty"`
	ExecuteCommandProvider    *ExecuteCommandOptions `json:"executeCommandProvider,omitempty"`
	CompletionProvider        *CompletionOptions     `json:"completionProvider,omitempty"`
	SignatureHelpProvider     *SignatureHelpOptions  `json:"signatureHelpProvider,omitempty"`

	DocumentFormattingProvider bool                 `json:"documentFormattingProvider,omitempty"`
	DocumentLinkProvider       *DocumentLinkOptions `json:"documentLinkProvider,omitempty"`
	RenameProvider             *RenameOptions       `json:"renameProvider,omitempty"`
	SelectionRangeProvider     bool                 `json:"selectionRangeProvider,omitempty"`
}

// RenameOptions advertises textDocument/rename, and whether the server answers
// textDocument/prepareRename too.
type RenameOptions struct {
	PrepareProvider bool `json:"prepareProvider,omitempty"`
}

// DocumentLinkOptions advertises textDocument/documentLink. The links come with
// their targets, so there is nothing to resolve.
type DocumentLinkOptions struct{}

// CodeLensOptions advertises textDocument/codeLens. Every lens comes complete.
type CodeLensOptions struct{}

// ExecuteCommandOptions advertises the workspace/executeCommand commands the
// server understands.
type ExecuteCommandOptions struct {
	Commands []string `json:"commands"`
}

// CompletionOptions advertises textDocument/completion support, the characters
// that trigger it, and whether the server resolves items lazily via
// completionItem/resolve (filling documentation only when an item is selected).
type CompletionOptions struct {
	TriggerCharacters []string `json:"triggerCharacters,omitempty"`
	ResolveProvider   bool     `json:"resolveProvider,omitempty"`
}

// SignatureHelpOptions advertises textDocument/signatureHelp. The first characters
// open the help, and the others only update one that is open.
type SignatureHelpOptions struct {
	TriggerCharacters   []string `json:"triggerCharacters,omitempty"`
	RetriggerCharacters []string `json:"retriggerCharacters,omitempty"`
}

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}
