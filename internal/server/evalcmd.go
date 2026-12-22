package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// The commands of the evaluation, for workspace/executeCommand.
const (
	// commandEvalHosts returns {hosts, selected}.
	commandEvalHosts = "nix-lsp.evalHosts"
	// commandEvalSelectHost takes a host of that list, or its name.
	commandEvalSelectHost = "nix-lsp.evalSelectHost"
	// commandEvalPreview returns {markdown}: how the packages would change.
	commandEvalPreview = "nix-lsp.evalPreview"
	// commandEvalTrace returns {trace}: all nix said about the present error.
	commandEvalTrace = "nix-lsp.evalTrace"
	// commandEvalConfigure takes the settings of initializationOptions.eval. It is
	// for the client itself, after the user changed a setting or trusted the
	// workspace, so the server does not advertise it.
	commandEvalConfigure = "nix-lsp.evalConfigure"
)

var evalCommands = []string{commandEvalHosts, commandEvalSelectHost, commandEvalPreview, commandEvalTrace}

func isEvalCommand(name string) bool {
	return name == commandEvalConfigure || slices.Contains(evalCommands, name)
}

func (h *Handler) evalCommand(ctx context.Context, name string, args []json.RawMessage) (any, error) {
	if name == commandEvalConfigure {
		var settings evalSettings
		if len(args) != 1 || json.Unmarshal(args[0], &settings) != nil {
			return nil, invalidParams("%s expects the evaluation settings", name)
		}
		h.configureEval(settings)
		return nil, nil
	}
	ev := h.evalNow()
	if ev == nil {
		return nil, invalidParams("evaluation is off. Turn on nixls.eval.enable in a workspace you trust")
	}
	engine, host, err := ev.selection(ctx)
	if name == commandEvalTrace {
		return map[string]string{"trace": ev.trace()}, nil
	}
	if err != nil {
		return nil, failed(err)
	}
	switch name {
	case commandEvalHosts:
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return map[string]any{"hosts": ev.hosts, "selected": host}, nil
	case commandEvalSelectHost:
		if len(args) != 1 {
			return nil, invalidParams("%s expects one configuration", name)
		}
		var wanted eval.Host
		if json.Unmarshal(args[0], &wanted.Name) != nil && json.Unmarshal(args[0], &wanted) != nil {
			return nil, invalidParams("%s expects a name", name)
		}
		if err := ev.selectHost(wanted); err != nil {
			return nil, invalidParams("%v", err)
		}
		return nil, nil
	}
	markdown, err := ev.preview(ctx, engine, host)
	if err != nil {
		return nil, failed(err)
	}
	return map[string]string{"markdown": markdown}, nil
}

// failed is an error the client shows as it is.
func failed(err error) error {
	if errors.Is(err, context.Canceled) {
		err = errors.New("the files changed or evaluation was turned off, so this stopped")
	}
	return &lsp.ResponseError{Code: errRequestFailed, Message: err.Error()}
}

// selectHost makes the user's choice the one that every answer is about, and
// remembers it.
func (ev *evaluation) selectHost(wanted eval.Host) error {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	i := slices.IndexFunc(ev.hosts, func(h eval.Host) bool {
		return h.Name == wanted.Name && (wanted.Kind == "" || h.Kind == wanted.Kind)
	})
	if i < 0 {
		return fmt.Errorf("there is no configuration %q. This flake has %s", wanted.Name, hostNames(ev.hosts))
	}
	if ev.host != ev.hosts[i] {
		ev.lastOptions = nil
	}
	ev.host = ev.hosts[i]
	ev.memory.Host = ev.host
	ev.memory.write(ev.cache, ev.root)
	if !ev.closed {
		ev.startUpdate(true)
	}
	return nil
}
