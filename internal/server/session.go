package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

const (
	// An edited document must be quiet for costFactor times what its last check
	// took before the next one, but at least for minDebounce and at most for
	// editDebounce. So typing in a large file does not check it all the time.
	costFactor   = 3
	minDebounce  = 10 * time.Millisecond
	editDebounce = 150 * time.Millisecond
	// maxBackground bounds the computes that serve anything but an edited
	// document. Those have one more slot to themselves, so they never wait for the
	// rest. Most of these computes wait for the disk; the gate in gate.go bounds
	// how many closed files are analyzed at a time.
	maxBackground = 64
)

// Document is an open editor buffer. An edit makes a new one.
type Document struct {
	URI     string // as the client spells it
	Version *int   // nil if the client sent none
	File    *facts.File

	checked atomic.Pointer[checked] // see check; nil until the first one
}

// Snapshot is one immutable view of everything diagnostics depend on, except
// the content of closed files, which is read from disk.
type Snapshot struct {
	Open     map[string]*Document               // by normalized path
	Disk     *project.State                     // nil until the first discovery
	Options  *dataset.Snapshot[*options.Index]  // nil until loaded
	Packages *dataset.Snapshot[*packages.Index] // nil until loaded
	Dialect  dialect.Dialect                    // Update puts every File of Open in it
	Own      *ownView                           // the options of the workspace, nil until something asks
	Eval     *evalProblem                       // the error in the saved configuration, nil if none or off
	Releases renamed.Releases                   // of the flake.lock in Disk
	Flakes   []*flakeData                       // those below the root with their own lock, in the order of Disk.Nested
	Root     string                             // the workspace directory, as long as Disk is nil
	GoFiles  int                                // goes up when Go files on disk change
	GoTests  int                                // goes up when Go tests on disk change
	Shell    shellResults                       // what ShellCheck said about scripts, nil if it is off
}

// Session owns the current Snapshot and the diagnostics published from it.
//
// These rules keep what the client sees in step with the state:
//
//  1. Update is the only way to change state. It installs the new snapshot and
//     marks every affected path dirty in one critical section.
//  2. The work set has one entry per path, so it needs no limit and never drops.
//  3. A path has one owner, from claim through publish. Marking a claimed path
//     cancels the owner, discards what it has not yet published, and runs the
//     path again on the newest snapshot. An older result cannot follow a newer
//     one.
//  4. What to show is a pure function of a snapshot and a path. Clearing is that
//     function returning nothing, not a separate operation.
//
// Only open documents keep their content and facts. A compute reads a closed file,
// and drops everything about it but the URI that has diagnostics to clear. A
// closed file without diagnostics leaves nothing behind.
//
// The disk is the one input that moves on its own. keeper in desired.go says how
// a change there reaches rule 1.
type Session struct {
	compute computeFunc
	publish func(context.Context, publishDiagnosticsParams)

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	snap       *Snapshot
	items      map[string]*workItem
	queue      []string // background paths, oldest first; may hold paths that no longer need work
	running    int
	background int         // of running
	wake       *time.Timer // the pending wake, nil if there is none
	wakeDue    time.Time
	pending    int           // paths that are dirty or owned
	idle       chan struct{} // closed while pending is 0

	goroutines int
	drained    chan struct{} // closed once ctx is cancelled and goroutines is 0
}

type computeFunc func(ctx context.Context, snap *Snapshot, path string) (Result, error)

type workItem struct {
	dirty     bool // needs a compute on a snapshot newer than the last claimed one
	queued    bool // is in Session.queue
	urgent    bool // the open document changed since its last completed compute
	notBefore time.Time
	cancel    context.CancelFunc // non-nil while a goroutine owns the path
	packages  bool               // the last completed compute asked for the packages
	goFiles   bool               // the last completed compute looked at Go files
	goTests   bool               // it looked at Go tests
	own       bool               // it asked for the options of the workspace
	// cost is the longest compute of the current text. Later ones find a part of
	// their answers ready.
	cost     time.Duration
	debounce time.Duration // of the next edit, 0 if no compute has ended yet

	// Only the owner touches these.
	shownURI string // where the client may have diagnostics for the path, "" if nowhere
	failed   bool   // the failure is already in the log
}

// NewSession returns an empty session. compute says what to show for a path.
// publish sends it to the client; it runs outside the session's lock, may block,
// and must return when its context ends.
func NewSession(compute computeFunc, publish func(context.Context, publishDiagnosticsParams)) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	idle := make(chan struct{})
	close(idle)
	return &Session{
		idle:    idle,
		compute: compute,
		publish: publish,
		ctx:     ctx,
		cancel:  cancel,
		snap:    &Snapshot{},
		items:   make(map[string]*workItem),
		drained: make(chan struct{}),
	}
}

// Snapshot returns the current state.
func (s *Session) Snapshot() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

// Update changes the state. change edits next, a private copy of the current
// snapshot, and must neither block nor keep next. Paths whose document changed
// are found by comparison, new options and a new dialect affect every file, and
// new packages, Go files or options of the workspace the files that asked for them.
// change returns the other affected paths, which are the Affected and Removed a Keeper
// reports.
func (s *Session) Update(change func(next *Snapshot) []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.snap
	next := *prev
	next.Open = make(map[string]*Document, len(prev.Open)+1)
	maps.Copy(next.Open, prev.Open)
	affected := change(&next)
	for path, doc := range next.Open {
		if file := doc.File.In(next.Dialect); file != doc.File {
			next.Open[path] = &Document{URI: doc.URI, Version: doc.Version, File: file}
		}
	}
	s.snap = &next

	for path, doc := range next.Open {
		old := prev.Open[path]
		if old == doc {
			continue
		}
		item := s.mark(path)
		item.urgent = true
		item.notBefore = time.Now()
		if old != nil {
			item.notBefore = item.notBefore.Add(cmp.Or(item.debounce, editDebounce))
		}
		item.cost = 0
	}
	for path := range prev.Open {
		if next.Open[path] == nil {
			s.mark(path).urgent = false
		}
	}
	for _, path := range affected {
		s.mark(path)
	}
	if next.Packages != prev.Packages {
		for path, item := range s.items {
			// A running compute may be about to ask.
			if item.packages || item.cancel != nil {
				s.mark(path)
			}
		}
	}
	if next.GoFiles != prev.GoFiles {
		for path, item := range s.items {
			if item.goFiles || item.cancel != nil {
				s.mark(path)
			}
		}
	}
	if next.GoTests != prev.GoTests {
		for path, item := range s.items {
			if item.goTests || item.cancel != nil {
				s.mark(path)
			}
		}
	}
	if next.Own != prev.Own {
		for path, item := range s.items {
			if item.own || item.cancel != nil {
				s.mark(path)
			}
		}
	}
	if next.Disk != nil {
		changedFor(prev.Flakes, next.Flakes, func(dir string) {
			for path := range next.Open {
				if next.flakeOf(path).Dir == dir || prev.flakeOf(path).Dir == dir {
					s.mark(path)
				}
			}
			for _, path := range next.Disk.FilesIn(dir) {
				s.mark(path)
			}
		}, func(dir string) {
			for path, item := range s.items {
				if (item.packages || item.cancel != nil) && next.flakeOf(path).Dir == dir {
					s.mark(path)
				}
			}
		})
		if prev.Disk == nil {
			// Only now is it known which flake each of them is in.
			for path := range next.Open {
				s.mark(path)
			}
		}
	}
	if next.Options != prev.Options || next.Dialect != prev.Dialect || next.Releases != prev.Releases {
		for path := range next.Open {
			s.mark(path)
		}
		if next.Disk != nil {
			for _, path := range next.Disk.Files {
				s.mark(path)
			}
		}
	}
	s.dispatch()
}

// Pending returns how many paths still need a compute or are in one.
func (s *Session) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending
}

// WaitIdle returns once the client has been sent everything the current snapshot
// calls for.
func (s *Session) WaitIdle(ctx context.Context) error {
	s.mu.Lock()
	idle := s.idle
	s.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// Go runs f until it returns or the session closes, when ctx ends.
func (s *Session) Go(f func(ctx context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spawn(func() {
		if err := guard(func() { f(s.ctx) }); err != nil {
			log.Printf("nixls: background task: %v", err)
		}
	})
}

// Close cancels all work and waits for it to stop, or for ctx to end. After it
// returns nil the session has no goroutines. Nothing new is published once it
// has been called.
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.ctx.Err() == nil {
		s.cancel()
		s.checkDrained()
	}
	s.mu.Unlock()
	select {
	case <-s.drained:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("server: session still busy: %w", ctx.Err())
	}
}

// The methods below need s.mu held, except run.

// mark records that path needs a compute on the current snapshot.
func (s *Session) mark(path string) *workItem {
	item := s.items[path]
	if item == nil {
		item = &workItem{}
		s.items[path] = item
	}
	if !item.dirty && item.cancel == nil {
		if s.pending == 0 {
			s.idle = make(chan struct{})
		}
		s.pending++
	}
	item.dirty = true
	if item.cancel != nil {
		item.cancel()
	}
	if !item.queued {
		item.queued = true
		s.queue = append(s.queue, path)
	}
	return item
}

// dispatch starts as much work as the limits allow: edited documents, then the
// other open ones, then closed files.
func (s *Session) dispatch() {
	if s.ctx.Err() != nil {
		return
	}
	for s.running <= maxBackground {
		path, urgent, due := s.nextOpen()
		if !due.IsZero() {
			s.wakeAt(due)
		}
		if !urgent && s.background >= maxBackground {
			return
		}
		if path == "" {
			path = s.nextClosed()
		}
		if path == "" {
			return
		}
		s.start(path, urgent)
	}
}

// nextOpen returns the open path to compute next, or "". due is when the first
// path still in its debounce becomes ready, or zero.
func (s *Session) nextOpen() (path string, urgent bool, due time.Time) {
	now := time.Now()
	var best *workItem
	for candidate := range s.snap.Open {
		item := s.items[candidate]
		if item == nil || !item.dirty || item.cancel != nil {
			continue
		}
		if item.notBefore.After(now) {
			if due.IsZero() || item.notBefore.Before(due) {
				due = item.notBefore
			}
			continue
		}
		if best == nil || item.urgent && !best.urgent ||
			item.urgent == best.urgent && item.notBefore.Before(best.notBefore) {
			best, path = item, candidate
		}
	}
	return path, best != nil && best.urgent, due
}

func (s *Session) nextClosed() string {
	for len(s.queue) > 0 {
		path := s.queue[0]
		s.queue = s.queue[1:]
		item := s.items[path]
		item.queued = false
		// nextOpen finds open paths and release queues running ones again.
		if item.dirty && item.cancel == nil && s.snap.Open[path] == nil {
			return path
		}
		s.forget(path, item)
	}
	s.queue = nil // frees the array
	return ""
}

func (s *Session) start(path string, urgent bool) {
	ctx, cancel := context.WithCancel(s.ctx)
	item, snap := s.items[path], s.snap
	item.dirty, item.cancel = false, cancel
	s.running++
	if !urgent {
		s.background++
	}
	s.spawn(func() {
		result, took, err := s.run(ctx, snap, path, item)
		s.mu.Lock()
		defer s.mu.Unlock()
		item.cost = max(item.cost, took)
		debounce := min(max(costFactor*item.cost, minDebounce), editDebounce)
		if err != nil { // it may have stopped early
			debounce = max(debounce, item.debounce)
		}
		item.debounce = debounce
		cancel()
		item.cancel = nil
		s.running--
		if !urgent {
			s.background--
		}
		if err == nil && !item.dirty {
			item.packages, item.own = result.UsesPackages, result.UsesOwn || result.UsesUnits
			item.goFiles, item.goTests = result.UsesGoFiles, result.UsesGoTests
		}
		if !item.dirty {
			item.urgent = false
			s.forget(path, item)
			if s.pending--; s.pending == 0 {
				close(s.idle)
				// A map never shrinks, and this one had an entry for every file.
				kept := make(map[string]*workItem, len(s.items))
				maps.Copy(kept, s.items)
				s.items = kept
			}
		} else if !item.queued {
			item.queued = true
			s.queue = append(s.queue, path)
		}
		s.dispatch()
	})
}

// run computes and publishes path as its owner, and returns what compute did and how
// long it took. It does not hold s.mu.
func (s *Session) run(ctx context.Context, snap *Snapshot, path string, item *workItem) (result Result, took time.Duration, err error) {
	start := time.Now()
	if panicked := guard(func() { result, err = s.compute(ctx, snap, path) }); panicked != nil {
		err = panicked
	}
	took = time.Since(start)
	if err != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return result, took, err
	}
	if err == nil {
		item.failed = false
	} else {
		// Show nothing instead of diagnostics for content that is gone. The path
		// is not retried until something it depends on changes.
		if !item.failed {
			item.failed = true
			log.Printf("nixls: diagnostics for %s: %v", path, err)
		}
		result = address(snap, path)
	}
	if ctx.Err() != nil {
		return result, took, err
	}
	if err := guard(func() { s.show(result, item) }); err != nil {
		log.Printf("nixls: publish diagnostics for %s: %v", path, err)
	}
	if result.then != nil {
		if err := guard(result.then); err != nil {
			log.Printf("nixls: after the diagnostics for %s: %v", path, err)
		}
	}
	return result, took, err
}

// show makes result the only diagnostics the client has for its path.
func (s *Session) show(result Result, item *workItem) {
	if old := item.shownURI; old != "" && old != result.URI {
		s.publish(s.ctx, publishDiagnosticsParams{URI: old, Diagnostics: []protocolDiagnostic{}})
		item.shownURI = ""
	}
	diagnostics := toProtocolDiagnostics(result.Diagnostics)
	if len(diagnostics) == 0 {
		if item.shownURI == "" {
			return // nothing to show or clear
		}
		diagnostics = []protocolDiagnostic{} // null is not a valid list
	}
	item.shownURI = result.URI
	s.publish(s.ctx, publishDiagnosticsParams{URI: result.URI, Version: result.Version, Diagnostics: diagnostics})
	if len(diagnostics) == 0 {
		item.shownURI = ""
	}
}

// forget drops an idle entry that holds nothing worth remembering. An open document
// keeps its debounce.
func (s *Session) forget(path string, item *workItem) {
	if s.snap.Open[path] == nil && !item.dirty && !item.queued && item.cancel == nil && item.shownURI == "" && !item.failed && !item.packages && !item.goFiles && !item.goTests && !item.own {
		delete(s.items, path)
	}
}

// wakeAt arranges a dispatch at due. One pending wake is enough: it moves forward if
// this one is due earlier, and dispatch arranges the next wake.
func (s *Session) wakeAt(due time.Time) {
	if s.wake != nil {
		if due.Before(s.wakeDue) {
			s.wakeDue = due
			s.wake.Reset(time.Until(due))
		}
		return
	}
	timer := time.NewTimer(time.Until(due))
	s.wake, s.wakeDue = timer, due
	s.spawn(func() {
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.ctx.Done():
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.wake = nil
		s.dispatch()
	})
}

// spawn is the only go statement in the session, so Close can wait for all.
func (s *Session) spawn(f func()) {
	if s.ctx.Err() != nil {
		return
	}
	s.goroutines++
	go func() {
		f()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.goroutines--
		s.checkDrained()
	}()
}

func (s *Session) checkDrained() {
	if s.ctx.Err() != nil && s.goroutines == 0 {
		close(s.drained)
	}
}

// guard turns a panic in f into an error that carries the stack.
func guard(f func()) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = fmt.Errorf("panic: %v\n%s", value, debug.Stack())
		}
	}()
	f()
	return nil
}
