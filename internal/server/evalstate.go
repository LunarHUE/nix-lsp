package server

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/eval"
)

// evalstate.go tells the client what the evaluation is doing, so that the client
// can show it without asking. The specification has no such notification, so only
// clients that ask for it in initializationOptions.evalState get it.

const (
	methodEvalState = "nixls/evalState"
	// maxStateError keeps the error short enough for one line of an editor.
	maxStateError = 200
)

// evalStateParams is the content of the notification. A client takes evaluation
// to be off until the first one comes.
type evalStateParams struct {
	Enabled bool `json:"enabled"`
	// Selected is null while no configuration is known.
	Selected *eval.Host `json:"selected"`
	Running  bool       `json:"running"`
	// Error is why the last evaluation failed. It stays while the next one runs.
	Error *string `json:"error"`
}

var evalOff = string(encodeState(evalStateParams{}))

func encodeState(state evalStateParams) json.RawMessage {
	content, _ := json.Marshal(state) // cannot fail for these types
	return content
}

// evalAnnouncer sends the state to the client.
type evalAnnouncer struct {
	wanted bool // set before the first evaluation

	mu   sync.Mutex // held while sending, so that an older state never comes last
	sent string
}

// evalStateChanged sends the state if it is not what the client knows. It reads the
// state later, in another goroutine, so a caller may hold ev.mu.
func (h *Handler) evalStateChanged() {
	a := &h.eval.announcer
	if !a.wanted {
		return
	}
	h.session.Go(func(ctx context.Context) {
		a.mu.Lock()
		defer a.mu.Unlock()
		state, ok := h.evalStateNow()
		content := encodeState(state)
		if !ok || string(content) == a.sent {
			return
		}
		a.sent = string(content)
		h.notify(ctx, methodEvalState, content)
	})
}

// evalStateNow returns false once the server is closing. The client then knows more
// than this would tell it.
func (h *Handler) evalStateNow() (evalStateParams, bool) {
	h.eval.mu.Lock()
	ev, closed := h.eval.current, h.eval.closed
	h.eval.mu.Unlock()
	if closed || ev == nil {
		return evalStateParams{}, !closed
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	state := evalStateParams{Enabled: true, Running: ev.running}
	if ev.host.Name != "" {
		host := ev.host
		state.Selected = &host
	}
	if ev.failure != "" {
		failure := ev.failure
		state.Error = &failure
	}
	return state, true
}

// setFailure keeps how the last evaluation ended. The caller holds ev.mu.
func (ev *evaluation) setFailure(err error) {
	ev.failure = ""
	if err != nil && !errors.Is(err, context.Canceled) {
		ev.failure = shorten(oneLine(err.Error()), maxStateError)
	}
}

// opened ends the start of an evaluation that has nothing to run.
func (ev *evaluation) opened(err error) {
	ev.mu.Lock()
	ev.setFailure(err)
	ev.running = false
	ev.mu.Unlock()
	ev.h.evalStateChanged()
}
