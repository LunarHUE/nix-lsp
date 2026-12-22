package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
)

// eval.go evaluates the user's configuration with internal/eval, when the user
// has turned that on and the editor says that the workspace is trusted. The other
// eval*.go files put the answers into hovers, definitions, diagnostics and
// completion. No request waits long for an evaluation.

const (
	// evalDebounce is how long the files must be quiet before an evaluation.
	evalDebounce = 1500 * time.Millisecond
	// evalHoverWait is how long a hover waits for a value. The question goes on, so
	// the next hover has it.
	evalHoverWait = 300 * time.Millisecond
	// evalDefinitionWait is longer, because without an answer there is nothing to
	// show.
	evalDefinitionWait = 2 * time.Second
	// evalIdle is how long an unused nix stays.
	evalIdle = 5 * time.Minute

	defaultEvalMemory  = 4096 // in MB
	defaultEvalTimeout = 180  // in seconds
	minEvalMemory      = 256
)

// evalSettings are the client's settings. Only the initialize request and the
// evalConfigure command carry them. workspace/didChangeConfiguration does not,
// because an editor may pass on what the workspace's own files say there.
type evalSettings struct {
	Enable           bool `json:"enable"`
	WorkspaceTrusted bool `json:"workspaceTrusted"`
	MemoryLimitMB    int  `json:"memoryLimitMB"`
	TimeoutSeconds   int  `json:"timeoutSeconds"`
}

// allowed reports whether code of the workspace may run.
func (s evalSettings) allowed() bool { return s.Enable && s.WorkspaceTrusted }

func (s evalSettings) withDefaults() evalSettings {
	if s.MemoryLimitMB <= 0 {
		s.MemoryLimitMB = defaultEvalMemory
	}
	s.MemoryLimitMB = max(s.MemoryLimitMB, minEvalMemory)
	if s.TimeoutSeconds <= 0 {
		s.TimeoutSeconds = defaultEvalTimeout
	}
	return s
}

// evalState is the part of the handler that owns the evaluation.
type evalState struct {
	mu sync.Mutex
	// available is set in the real server. Without it nothing here does anything.
	available bool
	cache     string // directory for the choices, the option lists and nix's own data
	settings  evalSettings
	current   *evaluation // nil when off
	closed    bool
	hinting   bool // the hint about this feature has been looked up or shown
	announcer evalAnnouncer
}

// EnableEvaluation lets the client turn on evaluation. Call it before initialize.
func (h *Handler) EnableEvaluation() {
	dir, err := os.UserCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "nixls: evaluation is not available: %v\n", err)
		return
	}
	h.enableEvaluation(filepath.Join(dir, "nixls", "eval"))
}

func (h *Handler) enableEvaluation(cache string) {
	h.eval.available, h.eval.cache = true, cache
	h.nix.builds = evalBuilds{h}
}

// startEval reads the settings in the initialize parameters.
func (h *Handler) startEval(params json.RawMessage) {
	var decoded struct {
		Options struct {
			Eval      json.RawMessage `json:"eval"`
			EvalState json.RawMessage `json:"evalState"`
		} `json:"initializationOptions"`
	}
	_ = json.Unmarshal(params, &decoded)
	var settings evalSettings
	if json.Unmarshal(decoded.Options.Eval, &settings) != nil {
		settings = evalSettings{}
	}
	h.eval.announcer.wanted = string(decoded.Options.EvalState) == "true"
	h.eval.announcer.sent = evalOff
	h.configureEval(settings)
}

// configureEval turns evaluation on or off, or starts it again with other limits.
func (h *Handler) configureEval(settings evalSettings) {
	settings = settings.withDefaults()
	s := &h.eval
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.available || s.closed || s.settings == settings {
		return
	}
	s.settings = settings
	old := s.current
	s.current = nil
	if old == nil && !settings.allowed() {
		return
	}
	if settings.allowed() {
		s.current = &evaluation{h: h, cache: s.cache, settings: settings, ready: make(chan struct{}), changed: make(chan struct{}), running: true}
		s.current.ctx, s.current.cancel = context.WithCancel(h.session.ctx)
	}
	next := s.current
	h.evalStateChanged()
	h.session.Go(func(context.Context) {
		if old != nil {
			old.close()
		}
		if next != nil {
			next.open()
		}
	})
}

// closeEval stops nix. The session waits for the goroutines.
func (h *Handler) closeEval() {
	s := &h.eval
	s.mu.Lock()
	s.closed = true
	current := s.current
	s.current = nil
	s.mu.Unlock()
	if current != nil {
		current.close()
	}
}

// evalNow returns the evaluation, or nil when it is off.
func (h *Handler) evalNow() *evaluation {
	h.eval.mu.Lock()
	defer h.eval.mu.Unlock()
	return h.eval.current
}

// evalFilesChanged evaluates again once the files have been quiet for a moment.
func (h *Handler) evalFilesChanged() {
	if ev := h.evalNow(); ev != nil {
		ev.schedule(evalDebounce)
	}
}

// evaluation is the evaluation of one workspace with one set of limits.
type evaluation struct {
	h        *Handler
	cache    string
	settings evalSettings
	ctx      context.Context
	cancel   context.CancelFunc
	// ready is closed when the configurations have been listed, or cannot be.
	ready chan struct{}

	mu      sync.Mutex
	closed  bool
	engine  *eval.Engine
	options *dataset.Store[*options.Index]
	root    string
	memory  evalMemory
	hosts   []eval.Host
	host    eval.Host
	timer   *time.Timer
	cancelU context.CancelFunc // stops the running update
	changed chan struct{}      // closed and replaced when the files change
	warned  string             // the last limit the user was told about
	// lastOptions stays in use while a newer list is made.
	lastOptions *dataset.Snapshot[*options.Index]
	// homeFiles are the files that turned out to set options of home-manager.
	homeFiles map[string]bool
	running   bool   // from the start, as open leads to the first update
	failure   string // how the last evaluation failed, or ""
}

// open waits for the workspace, then makes the engine and lists the
// configurations.
func (ev *evaluation) open() {
	_ = ev.h.keeper.WaitIdle(ev.ctx) // fails only when ev.ctx ends, and then so does all below
	workspace := ev.h.keeper.State()
	if workspace == nil || !workspace.HasFlake {
		close(ev.ready)
		ev.opened(nil)
		return
	}
	nix, err := nixcmd.Find()
	if err == nil {
		nix, err = filepath.Abs(nix)
	}
	data := filepath.Join(ev.cache, "nix")
	if err == nil {
		err = os.MkdirAll(data, 0o700)
	}
	if err != nil {
		message := "nixls cannot evaluate this flake: " + err.Error()
		if !errors.Is(err, nixcmd.ErrNotInstalled) || !ev.h.nixMissing(message) {
			ev.h.notifyClient("window/showMessage", messageWarning, message)
		}
		close(ev.ready)
		ev.opened(err)
		return
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if ev.closed {
		return
	}
	ev.root = workspace.Root
	ev.memory = readEvalMemory(ev.cache, ev.root)
	ev.homeFiles = map[string]bool{}
	ev.engine = eval.New(eval.Config{
		Nix: nix, Root: workspace.Root, DataDir: data, Memory: int64(ev.settings.MemoryLimitMB) << 20,
		Timeout: time.Duration(ev.settings.TimeoutSeconds) * time.Second, Idle: evalIdle,
	})
	ev.options = ev.optionStore()
	ev.startUpdate(false)
}

// close stops everything and takes back what was shown.
func (ev *evaluation) close() {
	ev.cancel()
	ev.mu.Lock()
	ev.closed = true
	if ev.timer != nil {
		ev.timer.Stop()
	}
	engine, store := ev.engine, ev.options
	ev.mu.Unlock()
	if engine != nil {
		// The store may be waiting for the engine, so the engine goes first.
		engine.Close()
		store.Close()
	}
	ev.setProblem(context.Background(), nil)
}

func (ev *evaluation) schedule(after time.Duration) {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if ev.closed || ev.engine == nil {
		return // open starts with the files as they are
	}
	if ev.timer != nil {
		ev.timer.Stop()
	}
	ev.timer = time.AfterFunc(after, func() {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		if !ev.closed {
			ev.startUpdate(true)
		}
	})
}

// startUpdate replaces the running update. The caller holds ev.mu.
func (ev *evaluation) startUpdate(check bool) {
	if ev.cancelU != nil {
		ev.cancelU()
	}
	ctx, cancel := context.WithCancel(ev.ctx)
	ev.cancelU = cancel
	ev.running = true
	ev.h.evalStateChanged()
	ev.h.session.Go(func(context.Context) {
		defer cancel()
		defer func() {
			ev.mu.Lock()
			if ctx.Err() == nil { // else a newer update runs
				ev.running = false
			}
			ev.mu.Unlock()
			ev.h.evalStateChanged()
		}()
		ev.update(ctx, check)
		returnMemory()
	})
}

// returnMemory gives the memory that reading results took back to the system, a
// little later, when nothing refers to it any more. Go would keep it for minutes.
func returnMemory() { time.AfterFunc(2*time.Second, debug.FreeOSMemory) }

// update looks at the files, lists the configurations and, with check, evaluates
// all of the chosen one.
func (ev *evaluation) update(ctx context.Context, check bool) {
	ev.refresh(ctx)
	hosts, err := ev.engine.Hosts(ctx)
	if ctx.Err() != nil {
		return
	}
	defer func() {
		select {
		case <-ev.ready:
		default:
			ev.mu.Lock()
			close(ev.ready)
			ev.mu.Unlock()
		}
	}()
	if err != nil {
		ev.report(ctx, eval.Host{}, err)
		return
	}
	host := ev.choose(hosts)
	ev.h.evalStateChanged()
	if host.Name == "" {
		ev.report(ctx, host, nil)
		return
	}
	key := ev.engine.OptionsKey(ctx, host)
	if ctx.Err() != nil {
		return
	}
	ev.options.Want(dataset.ID{Channel: key})
	if !check {
		return
	}
	// The other answers are of use while this runs.
	if err := ev.engine.Check(ctx, host); ctx.Err() == nil {
		ev.report(ctx, host, err)
	}
}

// refresh looks at the files, and lets go of what was known about older ones.
func (ev *evaluation) refresh(ctx context.Context) {
	if ev.engine.Refresh(ctx) {
		ev.mu.Lock()
		close(ev.changed)
		ev.changed = make(chan struct{})
		ev.mu.Unlock()
	}
}

// choose keeps the configuration the user picked. Without one it takes the one
// named like this machine, or the first, and says once which others there are.
func (ev *evaluation) choose(hosts []eval.Host) eval.Host {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	ev.hosts = hosts
	if slices.Contains(hosts, ev.memory.Host) {
		ev.host = ev.memory.Host
		return ev.host
	}
	if len(hosts) == 0 {
		ev.host = eval.Host{}
		return ev.host
	}
	if !slices.Contains(hosts, ev.host) {
		ev.host = hosts[0]
		name, _ := os.Hostname()
		name, _, _ = strings.Cut(name, ".")
		if i := slices.IndexFunc(hosts, func(h eval.Host) bool { return h.Name == name }); i >= 0 {
			ev.host = hosts[i]
		}
	}
	if len(hosts) > 1 && !ev.memory.Announced {
		ev.memory.Announced = true
		ev.memory.write(ev.cache, ev.root)
		others := slices.DeleteFunc(slices.Clone(hosts), func(h eval.Host) bool { return h == ev.host })
		ev.h.notifyClient("window/showMessage", messageInfo, fmt.Sprintf(
			"nixls shows the values of the configuration %s. This flake also has %s. To change it, run \"nixls: Select Configuration\".",
			ev.host.Name, hostNames(others)))
	}
	return ev.host
}

func hostNames(hosts []eval.Host) string {
	names := make([]string, len(hosts))
	for i, host := range hosts {
		names[i] = host.Name
	}
	if len(names) > 12 {
		names = append(names[:12], fmt.Sprintf("%d more", len(names)-12))
	}
	return strings.Join(names, ", ")
}

// selection returns the engine and the chosen configuration, after waiting at
// most until ctx ends for the first list of them.
func (ev *evaluation) selection(ctx context.Context) (*eval.Engine, eval.Host, error) {
	select {
	case <-ev.ready:
	case <-ev.ctx.Done():
		// Closed while it started, so ready may never be closed.
		return nil, eval.Host{}, ev.ctx.Err()
	case <-ctx.Done():
		return nil, eval.Host{}, ctx.Err()
	}
	problem := ev.h.session.Snapshot().Eval
	ev.mu.Lock()
	defer ev.mu.Unlock()
	switch {
	case ev.engine == nil || ev.closed:
		return nil, eval.Host{}, errors.New("there is no flake to evaluate")
	case ev.host.Name == "" && problem != nil:
		return nil, eval.Host{}, errors.New(problem.err.Message)
	case ev.host.Name == "":
		return nil, eval.Host{}, errors.New("this flake has no nixosConfigurations, darwinConfigurations or homeConfigurations")
	}
	return ev.engine, ev.host, nil
}

// report shows how an evaluation ended. A mistake in the configuration becomes a
// diagnostic. A limit becomes one message.
func (ev *evaluation) report(ctx context.Context, host eval.Host, err error) {
	ev.mu.Lock()
	if ctx.Err() == nil {
		ev.setFailure(err)
	}
	ev.mu.Unlock()
	if err == nil {
		ev.mu.Lock()
		ev.warned = ""
		ev.mu.Unlock()
		ev.setProblem(ctx, nil)
		return
	}
	var failure *eval.Error
	if errors.As(err, &failure) {
		ev.setProblem(ctx, ev.locate(host, failure))
		return
	}
	ev.setProblem(ctx, nil)
	ev.tell(err)
}

// tell shows a failure that is not a mistake in the configuration, such as a limit
// that was reached. It says the same thing once until an evaluation succeeds.
func (ev *evaluation) tell(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	message := "nixls: " + err.Error() + "."
	switch {
	case errors.Is(err, eval.ErrMemory):
		message += " nixls.eval.memoryLimitMB sets the limit."
	case errors.Is(err, eval.ErrTimeout):
		message += " nixls.eval.timeoutSeconds sets the limit."
	}
	ev.mu.Lock()
	again := ev.warned == message
	ev.warned = message
	ev.mu.Unlock()
	if !again {
		ev.h.notifyClient("window/showMessage", messageWarning, message)
	}
}
