package server

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
)

const testTimeout = 10 * time.Second

// recorder is a client that remembers the diagnostics it shows.
type recorder struct {
	mu      sync.Mutex
	shown   map[string]publishDiagnosticsParams
	changed chan struct{} // closed and replaced at each publish
}

func (r *recorder) Notify(_ context.Context, method string, params any) error {
	if params, ok := params.(publishDiagnosticsParams); ok {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.shown == nil {
			r.shown = make(map[string]publishDiagnosticsParams)
		}
		for _, d := range params.Diagnostics {
			if !slices.Contains(codes.All(), d.Code) && !shellcode.IsCode(d.Code) {
				panic("codes.All lacks " + d.Code)
			}
		}
		r.shown[params.URI] = params
		if r.changed != nil {
			close(r.changed)
			r.changed = nil
		}
	}
	return nil
}

func (r *recorder) at(uri string) ([]protocolDiagnostic, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return r.shown[uri].Diagnostics, r.changed
}

// captureNotifier also passes each publish on, in order.
type captureNotifier struct {
	recorder
	messages chan publishDiagnosticsParams
}

func (n *captureNotifier) Notify(ctx context.Context, method string, params any) error {
	_ = n.recorder.Notify(ctx, method, params)
	if params, ok := params.(publishDiagnosticsParams); ok {
		select {
		case n.messages <- params:
		case <-ctx.Done():
		}
	}
	return nil
}

// newTestHandler returns a handler whose client is a recorder.
func newTestHandler() *Handler {
	handler := NewHandler()
	handler.SetNotifier(&recorder{})
	return handler
}

// shown returns the diagnostics handler's client shows for uri now, and a channel
// that is closed when any change.
func shown(handler *Handler, uri string) ([]protocolDiagnostic, <-chan struct{}) {
	return handler.notifier.(interface {
		at(string) ([]protocolDiagnostic, <-chan struct{})
	}).at(uri)
}

// settle waits until the client has everything that follows from the events so
// far. A dataset that is still loading is not included.
func settle(t *testing.T, handler *Handler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := handler.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle error = %v", err)
	}
}

// settled returns what the client shows for uri after settle.
func settled(t *testing.T, handler *Handler, uri string) []protocolDiagnostic {
	t.Helper()
	settle(t, handler)
	diagnostics, _ := shown(handler, uri)
	return diagnostics
}

// waitForDiagnostics checks that the client ends up showing want diagnostics.
func waitForDiagnostics(t *testing.T, handler *Handler, uri string, want int) []protocolDiagnostic {
	t.Helper()
	got := settled(t, handler, uri)
	if len(got) != want {
		t.Fatalf("%s shows %d diagnostics, want %d: %+v", uri, len(got), want, got)
	}
	return got
}

// waitForDiagnosticCode waits for a diagnostic with the given code, which may
// need a dataset to load.
func waitForDiagnosticCode(t *testing.T, handler *Handler, uri, code string) protocolDiagnostic {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		diagnostics, changed := shown(handler, uri)
		if d, ok := diagnosticWithCode(diagnostics, code); ok {
			return d
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("no %q on %s; it shows %+v", code, uri, diagnostics)
		}
	}
}

// diagnosticWithCode returns the first diagnostic with code, or ok=false.
func diagnosticWithCode(diags []protocolDiagnostic, code string) (protocolDiagnostic, bool) {
	for _, d := range diags {
		if d.Code == code {
			return d, true
		}
	}
	return protocolDiagnostic{}, false
}

func waitForPublish(t *testing.T, notifier *captureNotifier, uri string, diagnosticCount int) publishDiagnosticsParams {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		select {
		case params := <-notifier.messages:
			if params.URI == uri && len(params.Diagnostics) == diagnosticCount {
				return params
			}
		case <-deadline:
			t.Fatalf("timed out waiting for publishDiagnostics uri=%s count=%d", uri, diagnosticCount)
		}
	}
}
