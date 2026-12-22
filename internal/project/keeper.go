package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

// pollInterval is how often a Keeper looks for changes nobody reported.
const pollInterval = 2 * time.Second

var errClosed = errors.New("project: keeper is closed")

// Change describes one finished refresh.
type Change struct {
	// State is the reading that is now current.
	State *State
	// Affected lists the files to diagnose again, sorted: new and touched ones,
	// and those whose imports, flake or lock now look different.
	Affected []string
	// Removed lists workspace files that are gone and not open, sorted.
	Removed []string
}

// Keeper owns what the server believes about workspace files and git. A single
// goroutine refreshes that belief, always from the path given to Start, and
// reports each refresh as a Change.
//
// Paths passed to a Keeper must be absolute and clean, and one file must always
// be spelled the same way.
type Keeper struct {
	onChange func(Change)
	ctx      context.Context // ends on Close
	cancel   context.CancelFunc
	done     chan struct{} // closed when the goroutine has returned
	wake     chan struct{}

	mu      sync.Mutex
	start   string
	state   *State
	dirty   bool // a refresh is wanted
	failed  bool // the last refresh failed; Poll tries again
	busy    bool // a refresh is wanted or running
	idle    chan struct{}
	touched map[string]bool
	open    map[string]bool
	records map[string]record
}

// record is what Track last returned for a source.
type record struct {
	refs  []imports.Ref
	found []imports.Import
}

// NewKeeper returns a Keeper that knows nothing until Start. It calls onChange,
// which may be nil, from its own goroutine after each refresh. onChange may call
// any method except WaitIdle and Close.
func NewKeeper(onChange func(Change)) *Keeper {
	return newKeeper(onChange, pollInterval)
}

func newKeeper(onChange func(Change), poll time.Duration) *Keeper {
	k := &Keeper{
		onChange: onChange,
		done:     make(chan struct{}),
		wake:     make(chan struct{}, 1),
		idle:     make(chan struct{}),
		touched:  map[string]bool{},
		open:     map[string]bool{},
		records:  map[string]record{},
	}
	close(k.idle)
	k.ctx, k.cancel = context.WithCancel(context.Background())
	go k.run(poll)
	return k
}

// Start discovers the workspace containing path, "" for none.
func (k *Keeper) Start(path string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.start = path
	k.requestLocked()
}

// Touch asks for a refresh because paths may have changed. It never blocks, and
// calls made while a refresh runs lead to one more refresh.
func (k *Keeper) Touch(paths ...string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, path := range paths {
		k.touched[path] = true
	}
	k.requestLocked()
}

func (k *Keeper) requestLocked() {
	k.dirty = true
	if !k.busy {
		k.busy = true
		k.idle = make(chan struct{})
	}
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// State returns the current reading, nil until the first refresh succeeds.
func (k *Keeper) State() *State {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state
}

// Resolve finds where refs in source lead right now.
func (k *Keeper) Resolve(source string, refs []imports.Ref) []imports.Import {
	return newProber(k.State()).probe(source, refs)
}

// Track is Resolve for diagnostics: when a refresh later finds a different
// answer, its Change lists source as affected. Call it even without refs, so
// that touching source and changing the flake are noticed.
func (k *Keeper) Track(source string, refs []imports.Ref) []imports.Import {
	for {
		state := k.State()
		found := newProber(state).probe(source, refs)
		k.mu.Lock()
		// A refresh re-probes every record that exists when it installs its
		// State. This one would be missed if that happened since the probe.
		if k.state == state {
			k.records[source] = record{refs, found}
			k.mu.Unlock()
			return found
		}
		k.mu.Unlock()
	}
}

// Refers reports whether a source given to Track names the regular file at path.
func (k *Keeper) Refers(path string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, r := range k.records {
		if slices.ContainsFunc(r.found, func(i imports.Import) bool { return i.Regular && i.Path == path }) {
			return true
		}
	}
	return false
}

// SetOpen says whether the editor has source open. Poll watches the imports of
// open files, and records of closed files last while the workspace has them.
func (k *Keeper) SetOpen(source string, open bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if open {
		k.open[source] = true
	} else {
		delete(k.open, source)
	}
}

// Poll asks for a refresh if the root, the lock, the git index or an import of
// an open file changed without a Touch. The Keeper also does this by itself
// every two seconds.
func (k *Keeper) Poll() {
	k.mu.Lock()
	start, state, changed := k.start, k.state, k.failed
	watched := map[string]record{}
	for source := range k.open {
		if r, ok := k.records[source]; ok {
			watched[source] = r
		}
	}
	k.mu.Unlock()
	if state == nil && !changed {
		return
	}
	changed = changed || state.changed(start)
	p := newProber(state)
	for source, r := range watched {
		changed = changed || !slices.Equal(p.probe(source, r.refs), r.found)
	}
	if changed {
		k.Touch()
	}
}

// GitAdd stages the untracked regular file at path and asks for a refresh.
func (k *Keeper) GitAdd(ctx context.Context, path string) error {
	if k.ctx.Err() != nil {
		return errClosed
	}
	p := newProber(k.State())
	if p.status(path) != imports.Untracked {
		return fmt.Errorf("git add: %s is not an untracked file of the workspace repository", path)
	}
	rel, _ := p.inRepo(path)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(k.ctx, cancel)()
	top := p.state.repo.top
	if err := gitAdd(ctx, top, filepath.Join(top, filepath.FromSlash(rel))); err != nil {
		return err
	}
	k.Touch(path)
	return nil
}

// WaitIdle returns once no refresh is wanted or running and onChange has
// returned. A refresh that failed counts as finished.
func (k *Keeper) WaitIdle(ctx context.Context) error {
	k.mu.Lock()
	idle := k.idle
	k.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-k.ctx.Done():
		return errClosed
	}
}

// Close stops the Keeper and waits for its goroutine, including a running
// onChange. The last State stays readable.
func (k *Keeper) Close() {
	k.cancel()
	<-k.done
}

func (k *Keeper) run(poll time.Duration) {
	defer close(k.done)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-k.ctx.Done():
			return
		case <-ticker.C:
			guard(k.Poll)
		case <-k.wake:
			guard(k.refresh)
			k.mu.Lock()
			if k.busy && !k.dirty {
				k.busy = false
				close(k.idle)
			}
			k.mu.Unlock()
		}
	}
}

// guard logs a panic in f instead of letting it end the server. The next Touch
// starts over.
func guard(f func()) {
	defer func() {
		if value := recover(); value != nil {
			log.Printf("nixls: refresh workspace: panic: %v\n%s", value, debug.Stack())
		}
	}()
	f()
}

func (k *Keeper) refresh() {
	k.mu.Lock()
	if !k.dirty || k.ctx.Err() != nil {
		k.mu.Unlock()
		return
	}
	k.dirty = false
	start, old, touched := k.start, k.state, k.touched
	k.touched = map[string]bool{}
	k.mu.Unlock()

	next, err := discover(k.ctx, start)

	k.mu.Lock()
	k.failed = err != nil
	if err != nil {
		maps.Copy(k.touched, touched)
		k.mu.Unlock()
		return
	}
	k.state = next // from here on Track answers by next
	before := maps.Clone(k.records)
	k.mu.Unlock()

	p := newProber(next)
	after := make(map[string][]imports.Import, len(before))
	for source, r := range before {
		if k.ctx.Err() != nil {
			return
		}
		after[source] = p.probe(source, r.refs)
	}

	change := k.install(old, next, touched, before, after)
	if k.onChange != nil && k.ctx.Err() == nil {
		k.onChange(change)
	}
}

// install stores the new probe results and works out what the refresh changed.
func (k *Keeper) install(old, next *State, touched map[string]bool, before map[string]record, after map[string][]imports.Import) Change {
	if old == nil {
		old = &State{}
	}
	newFlake := old.Root != next.Root || old.HasFlake != next.HasFlake
	newLock := !bytes.Equal(old.Lock, next.Lock)
	lockAffects := func(path string) bool {
		if !newLock {
			return false
		}
		rel, _ := next.Rel(path)
		return rel == "flake.nix"
	}
	affected := map[string]bool{}
	for _, path := range next.Files {
		if touched[path] || !old.hasFile(path) || lockAffects(path) {
			affected[path] = true
		}
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	for source, was := range before {
		if !k.open[source] && !next.hasFile(source) {
			delete(k.records, source)
			continue
		}
		if touched[source] || newFlake || lockAffects(source) {
			affected[source] = true
		}
		// Track may have stored a newer answer by now.
		if !slices.Equal(after[source], was.found) && slices.Equal(k.records[source].found, was.found) {
			k.records[source] = record{was.refs, after[source]}
			affected[source] = true
		}
	}
	var removed []string
	for _, path := range old.Files {
		if !next.hasFile(path) && !k.open[path] {
			removed = append(removed, path)
		}
	}
	return Change{State: next, Affected: slices.Sorted(maps.Keys(affected)), Removed: removed}
}
