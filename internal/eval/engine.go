// Package eval evaluates one flake configuration with the installed nix and
// answers questions about it.
//
// The work happens in one child process, `nix repl`, which loads the flake once
// and keeps what it has evaluated. It is always pure, cannot build, and is killed
// when it uses too much memory, takes too long, or the files change. The package
// decides nothing about permission: callers must have the user's consent before
// they create an Engine, because evaluation runs code from the workspace.
package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Config says what to evaluate and with which limits.
type Config struct {
	// Nix is the absolute path of the nix command.
	Nix string
	// Root is the directory that holds flake.nix.
	Root string
	// DataDir keeps what nix writes about a session. It must not be the user's.
	DataDir string
	// Memory is the most the child may use, in bytes.
	Memory int64
	// Timeout bounds one question, loading the flake included.
	Timeout time.Duration
	// Idle is how long an unused child stays.
	Idle time.Duration
}

// The order in which waiting questions run.
const (
	priorityAsk = iota
	priorityPreview
	priorityCheck
	priorityList
)

// oldStates is how many earlier states of the files keep their results.
const oldStates = 4

// Engine answers questions about the flake in Config.Root. One child runs at a
// time, whatever the number of callers. Every result belongs to a state of the
// files on disk: Refresh looks for a new state and drops work on the old one.
type Engine struct {
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc
	lane   lane

	// refresh orders calls of Refresh.
	refresh sync.Mutex
	mu      sync.Mutex
	current *state
	old     []*state // newest last

	// The rest belongs to the holder of the lane.
	sess      *session
	sessState *state
	checked   bool  // the probe has run
	unsafe    error // why the installed nix is not used
	lastUse   time.Time
	idle      *time.Timer
	peak      int64
	starts    int
}

// state is one version of the files, and the answers about it.
type state struct {
	key    string
	ctx    context.Context
	cancel context.CancelFunc
	calls  map[string]*call // guarded by Engine.mu
	// load says why the flake does not load. stuck is set after two children were
	// killed, so that no third is tried. The holder of the lane owns both.
	load  error
	stuck error
	kills int
}

type call struct {
	done  chan struct{}
	value any
	err   error
}

// New returns an engine. It runs nothing until the first question.
func New(cfg Config) *Engine {
	e := &Engine{cfg: cfg}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	return e
}

// Close kills the child and waits for it. No question starts one after this.
func (e *Engine) Close() {
	e.cancel() // ends every state too
	if e.lane.acquire(context.Background(), priorityAsk) == nil {
		e.drop()
		e.lane.release()
	}
}

// Refresh looks at the files on disk and reports whether they changed since the
// last call. If so it kills the work on the old state. If not, questions that
// failed for a reason outside the files may be asked again.
func (e *Engine) Refresh(ctx context.Context) bool {
	e.refresh.Lock()
	defer e.refresh.Unlock()
	key := stateKey(ctx, e.cfg.Root)

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil && e.current.key == key {
		for name, c := range e.current.calls {
			if isDone(c) && c.err != nil && !isConfigError(c.err) {
				delete(e.current.calls, name)
			}
		}
		go e.settle(e.current, true)
		return false
	}
	next := &state{key: key, calls: map[string]*call{}}
	if e.current != nil {
		e.current.cancel()
		e.old = append(e.old, e.current)
	}
	for i, s := range e.old {
		if s.key == key {
			// Back to an earlier version, by an undo or a git checkout.
			for name, c := range s.calls {
				if isDone(c) && (c.err == nil || isConfigError(c.err)) {
					next.calls[name] = c
				}
			}
			e.old = append(e.old[:i], e.old[i+1:]...)
			break
		}
	}
	if len(e.old) > oldStates {
		e.old = e.old[len(e.old)-oldStates:]
	}
	next.ctx, next.cancel = context.WithCancel(e.ctx)
	e.current = next
	go e.settle(next, false)
	return true
}

func isDone(c *call) bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func isConfigError(err error) bool {
	var failure *Error
	return errors.As(err, &failure)
}

// settle ends a child that serves another state. With retry it forgets why the
// flake did not load and how often the child was killed.
func (e *Engine) settle(st *state, retry bool) {
	// Only a retry must come before the next question. Without it, a question for
	// st ends the old child itself, so this must not interrupt one.
	priority := priorityList
	if retry {
		priority = priorityAsk
	}
	if e.lane.acquire(st.ctx, priority) != nil {
		return
	}
	defer e.lane.release()
	if e.sess != nil && e.sessState != st {
		e.drop()
	}
	if retry {
		st.load, st.stuck, st.kills = nil, nil, 0
	}
}

// now returns the current state, and looks at the files the first time.
func (e *Engine) now(ctx context.Context) *state {
	e.mu.Lock()
	st := e.current
	e.mu.Unlock()
	if st == nil {
		e.Refresh(ctx)
		e.mu.Lock()
		st = e.current
		e.mu.Unlock()
	}
	return st
}

// ask returns the answer to a question, from an earlier call when there was one
// for this state. The work goes on when ctx ends, so that a later call finds it.
func ask[T any](ctx context.Context, e *Engine, priority int, key string, work func(context.Context, *session) (T, error)) (T, error) {
	var zero T
	st := e.now(ctx)
	e.mu.Lock()
	c := st.calls[key]
	if c == nil {
		c = &call{done: make(chan struct{})}
		st.calls[key] = c
		go func() {
			value, err := run(e, st, priority, work)
			e.mu.Lock()
			c.value, c.err = value, err
			if errors.Is(err, context.Canceled) {
				delete(st.calls, key)
			}
			e.mu.Unlock()
			close(c.done)
		}()
	}
	e.mu.Unlock()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.done:
	}
	if c.err != nil {
		return zero, c.err
	}
	return c.value.(T), nil
}

// maxYields is how often one question gives way to more urgent ones.
const maxYields = 30

// run does work in the child for st once it is its turn. A question that gave way
// waits for its next turn and goes on with what nix has already evaluated.
func run[T any](e *Engine, st *state, priority int, work func(context.Context, *session) (T, error)) (T, error) {
	left := e.cfg.Timeout
	for yields := 0; ; yields++ {
		value, used, err := turn(e, st, priority, left, yields < maxYields, work)
		if !errors.Is(err, errInterrupted) || yields > maxYields+3 {
			return value, err
		}
		left = max(left-used, time.Second)
	}
}

// turn does work with at most left of time, and says how much it used.
func turn[T any](e *Engine, st *state, priority int, left time.Duration, yields bool, work func(context.Context, *session) (T, error)) (value T, used time.Duration, err error) {
	wanted, err := e.lane.enter(st.ctx, priority)
	if err != nil {
		return value, 0, err
	}
	defer e.lane.release()
	defer e.used()
	began := time.Now()
	defer func() { used = time.Since(began) }()
	ctx, cancel := context.WithTimeout(st.ctx, left)
	defer cancel()
	for {
		if st.stuck != nil {
			return value, 0, st.stuck
		}
		reused := e.sess != nil && e.sessState == st
		err := e.open(ctx, st)
		if err == nil {
			if yields {
				e.sess.yield = wanted
			}
			answer, failure := work(ctx, e.sess)
			if e.sess != nil {
				e.sess.yield = nil
			}
			if failure == nil {
				return answer, 0, nil
			}
			err = failure
		}
		if e.sess != nil && e.sess.dead {
			e.drop()
		}
		if reused && (errors.Is(err, errEnded) || errors.Is(err, ErrMemory)) {
			// It died between two questions, or was already large from the earlier
			// ones. A new one starts empty.
			continue
		}
		if errors.Is(err, ErrMemory) || errors.Is(err, ErrTimeout) {
			if st.kills++; st.kills >= 2 {
				st.stuck = err
			}
		}
		return value, 0, e.explain(err)
	}
}

// explain puts the limits into words.
func (e *Engine) explain(err error) error {
	switch {
	case errors.Is(err, ErrMemory):
		return fmt.Errorf("%w: it needed more than the limit of %d MB and was stopped", err, e.cfg.Memory>>20)
	case errors.Is(err, ErrTimeout):
		return fmt.Errorf("%w: it was stopped after %v", err, e.cfg.Timeout)
	}
	return err
}

// open makes e.sess a session for st. The caller holds the lane.
func (e *Engine) open(ctx context.Context, st *state) error {
	if e.sess != nil && e.sessState == st {
		return nil
	}
	e.drop()
	if st.load != nil {
		return st.load
	}
	s, err := e.start(ctx, "")
	if err != nil {
		if isConfigError(err) {
			st.load = err
		}
		return err
	}
	e.sess, e.sessState = s, st
	return nil
}

// start loads the flake as it is on disk, or at a git revision.
func (e *Engine) start(ctx context.Context, rev string) (*session, error) {
	if err := e.probe(ctx); err != nil {
		return nil, err
	}
	src := findSource(ctx, e.cfg.Root)
	ref := src.ref(rev)
	store, err := storePath(ctx, e.cfg.Nix, e.cfg.DataDir, ref, src)
	if err != nil {
		return nil, err
	}
	s, err := startSession(e.cfg.Nix, e.cfg.DataDir, ref, e.cfg.Memory, files{root: src.top, store: store})
	if err != nil {
		return nil, err
	}
	e.starts++
	prepare(s)
	// The first answer comes only when the flake has loaded.
	if err := s.ask(ctx, "1", nil); err != nil {
		e.note(s)
		s.close()
		return nil, err
	}
	return s, nil
}

// probe checks once that this nix takes the flags that make evaluation safe. A
// nix that ignored them would give the evaluated code more than it should have.
func (e *Engine) probe(ctx context.Context) error {
	if e.checked {
		return e.unsafe
	}
	s, err := startSession(e.cfg.Nix, e.cfg.DataDir, "", e.cfg.Memory, files{})
	if err != nil {
		return err
	}
	defer s.close()
	var impure bool
	if err := s.ask(ctx, "builtins ? currentSystem || (builtins.tryEval (builtins.getEnv \"PATH\")).value != \"\"", &impure); err != nil {
		if ctx.Err() == nil {
			e.checked, e.unsafe = true, fmt.Errorf("the installed nix cannot be used: %w", err)
			return e.unsafe
		}
		return err
	}
	e.checked = true
	if impure {
		e.unsafe = errors.New("the installed nix does not evaluate in pure mode, so nixls does not use it")
	}
	return e.unsafe
}

// drop ends the child. The caller holds the lane.
func (e *Engine) drop() {
	if e.sess != nil {
		e.note(e.sess)
		e.sess.close()
		e.sess, e.sessState = nil, nil
	}
}

func (e *Engine) note(s *session) { e.peak = max(e.peak, s.peak.Load()) }

// used starts the idle clock again. The caller holds the lane.
func (e *Engine) used() {
	e.lastUse = time.Now()
	if e.sess == nil {
		return
	}
	if e.idle != nil {
		e.idle.Reset(e.cfg.Idle)
		return
	}
	e.idle = time.AfterFunc(e.cfg.Idle, func() {
		if e.lane.acquire(e.ctx, priorityList) != nil {
			return
		}
		defer e.lane.release()
		// It may have waited here for a long question.
		if time.Since(e.lastUse) >= e.cfg.Idle {
			e.drop()
		}
	})
}

// lane lets one holder in at a time, the lowest priority number first.
type lane struct {
	mu      sync.Mutex
	taken   bool
	holder  int           // priority of the holder
	wanted  chan struct{} // closed when someone more urgent waits
	waiting []*waiter     // in order of arrival
}

type waiter struct {
	priority int
	ready    chan struct{}
	wanted   chan struct{} // set before ready is closed
}

func (l *lane) acquire(ctx context.Context, priority int) error {
	_, err := l.enter(ctx, priority)
	return err
}

// take makes someone the holder. The caller holds l.mu.
func (l *lane) take(priority int) chan struct{} {
	l.taken, l.holder, l.wanted = true, priority, make(chan struct{})
	return l.wanted
}

// enter waits for a turn. The channel closes when the holder should give way.
func (l *lane) enter(ctx context.Context, priority int) (<-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	if !l.taken {
		defer l.mu.Unlock()
		return l.take(priority), nil
	}
	if priority < l.holder {
		select {
		case <-l.wanted:
		default:
			close(l.wanted)
		}
	}
	w := &waiter{priority: priority, ready: make(chan struct{})}
	l.waiting = append(l.waiting, w)
	l.mu.Unlock()
	select {
	case <-w.ready:
		return w.wanted, nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	for i, other := range l.waiting {
		if other == w {
			l.waiting = append(l.waiting[:i], l.waiting[i+1:]...)
			l.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	l.mu.Unlock()
	// It was handed over in the meantime.
	l.release()
	return nil, ctx.Err()
}

func (l *lane) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := -1
	for i, w := range l.waiting {
		if next < 0 || w.priority < l.waiting[next].priority {
			next = i
		}
	}
	if next < 0 {
		l.taken = false
		return
	}
	w := l.waiting[next]
	l.waiting = append(l.waiting[:next], l.waiting[next+1:]...)
	w.wanted = l.take(w.priority)
	close(w.ready)
}

// cacheKey joins the parts of a question's name so that no two are the same.
func cacheKey(parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&b, "%d:%s", len(part), part)
	}
	return b.String()
}
