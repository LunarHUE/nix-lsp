package project

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

// pollInterval is how often a Keeper looks for changes nobody reported.
const pollInterval = 2 * time.Second

// sweepInterval is the least time between two readings of the whole workspace
// that nobody asked for. Editors lose events: VS Code, for one, reports a deleted
// directory but not the files in it.
const sweepInterval = time.Minute

var errClosed = errors.New("project: keeper is closed")

// Change describes one finished refresh.
type Change struct {
	// State is the reading that is now current.
	State *State
	// Affected lists the files to diagnose again, sorted: new and touched ones,
	// and those whose imports, flake or lock now look different. Of the files below a
	// nested flake with another lock it has only the flake.nix; compare State.Nested
	// for the rest.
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
	whole   bool // it must read the whole workspace
	failed  bool // the last refresh failed; Poll tries again
	busy    bool // a refresh is wanted or running
	idle    chan struct{}
	touched map[string]bool
	open    map[string]bool
	records map[string]record // sources without refs have none
	broken  map[string]bool   // sources with a ref that leads nowhere

	sweep   time.Duration
	swept   time.Time // when the whole workspace was last read
	partial bool      // a refresh since then read only what was touched

	// See locks.go.
	locks      map[string]*lockRecord // by source
	locksDirty bool                   // another look is wanted
	locksIdle  chan struct{}          // closed when runLocks ends, nil while it does not run
	lockRuns   int                    // how often it ended
	compared   map[string]bool        // only runLocks uses it

	files map[string]map[string]string // the stamps from TrackFiles, by source
}

// record is what Track last found for a source. A workspace has one for every
// file with imports, so it leaves out what the source and the refs tell.
type record struct {
	base string // where relative paths start, "" for the directory of the source
	refs []lead
}

// lead is a Ref and its Target.
type lead struct {
	literal    string
	exists     imports.Existence
	git        imports.GitStatus
	viaDefault bool
	generated  bool
	regular    bool
}

func newRecord(source string, found []imports.Import) record {
	if len(found) == 0 {
		return record{}
	}
	r := record{base: sourceBase(source), refs: make([]lead, len(found))}
	if r.base == filepath.Dir(source) {
		r.base = ""
	}
	for i, f := range found {
		r.refs[i] = lead{f.Literal, f.Exists, f.Git, f.ViaDefault, f.Generated, f.Regular}
	}
	return r
}

func (r record) equal(other record) bool {
	return r.base == other.base && slices.Equal(r.refs, other.refs)
}

func (r record) broken() bool {
	return slices.ContainsFunc(r.refs, func(l lead) bool { return l.exists != imports.Present })
}

// probeAgain returns the record source would get now if only the refs at the given
// places in r may lead elsewhere.
func (p *prober) probeAgain(source string, r record, places []int) record {
	refs := make([]imports.Ref, len(places))
	for i, at := range places {
		refs[i].Literal = r.refs[at].literal
	}
	again := newRecord(source, p.probe(source, refs))
	next := record{again.base, slices.Clone(r.refs)}
	for i, at := range places {
		next.refs[at] = again.refs[i]
	}
	return next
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
		broken:   map[string]bool{},
		locks:    map[string]*lockRecord{},
		compared: map[string]bool{},
		files:    map[string]map[string]string{},
		sweep:    sweepInterval,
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
	k.start, k.whole = path, true
	k.requestLocked()
}

// Touch asks for a refresh because paths may have changed. The refresh looks at
// those paths only, or without any at the whole workspace. It never blocks, and
// calls made while a refresh runs lead to one more refresh.
func (k *Keeper) Touch(paths ...string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, path := range paths {
		k.touched[path] = true
	}
	k.whole = k.whole || len(paths) == 0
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

func (k *Keeper) recordLocked(source string, r record) {
	delete(k.records, source)
	delete(k.broken, source)
	if len(r.refs) > 0 {
		k.records[source] = r
	}
	if r.broken() {
		k.broken[source] = true
	}
}

// Compact moves the records together. Those made while a workspace is indexed lie
// between the garbage of its files, and keep much more memory than their size.
func (k *Keeper) Compact() {
	k.mu.Lock()
	defer k.mu.Unlock()
	count := 0
	for _, r := range k.records {
		count += len(r.refs)
	}
	all := make([]lead, 0, count)
	records := make(map[string]record, len(k.records))
	for source, r := range k.records {
		from := len(all)
		all = append(all, r.refs...)
		records[source] = record{r.base, all[from:len(all):len(all)]}
	}
	literals := make([]string, count)
	for i := range all {
		literals[i] = all[i].literal
	}
	pack(literals)
	for i := range all {
		all[i].literal = literals[i]
	}
	k.records = records
}

// Resolve finds where refs in source lead right now.
func (k *Keeper) Resolve(source string, refs []imports.Ref) []imports.Import {
	return newProber(k.State()).probe(source, refs)
}

// Track is Resolve for diagnostics: when a refresh later finds a different
// answer, its Change lists source as affected.
func (k *Keeper) Track(source string, refs []imports.Ref) []imports.Import {
	for {
		state := k.State()
		found := newProber(state).probe(source, refs)
		k.mu.Lock()
		// A refresh re-probes every record that exists when it installs its
		// State. This one would be missed if that happened since the probe.
		if k.state == state {
			k.recordLocked(source, newRecord(source, found))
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
	name := filepath.Base(path)
	for source, r := range k.records {
		base := r.base
		if base == "" {
			base = filepath.Dir(source)
		}
		if slices.ContainsFunc(r.refs, func(l lead) bool {
			return l.regular && strings.HasSuffix(l.literal, name) && filepath.Join(base, filepath.FromSlash(l.literal)) == path
		}) {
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
// an open file changed without a Touch, or if it is time to look for changes that
// nobody reported. It also calls CheckLocks and CheckFiles. The Keeper does all this by
// itself every two seconds.
func (k *Keeper) Poll() {
	k.CheckFiles()
	k.mu.Lock()
	k.checkLocksLocked()
	start, state := k.start, k.state
	changed := k.failed || k.partial && time.Since(k.swept) >= k.sweep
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
	p, all := newProber(state), moves{all: true}
	for source, r := range watched {
		changed = changed || !p.probeAgain(source, r, all.leads(state, source, r)).equal(r)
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

// Close stops the Keeper and waits for its goroutines, including a running
// onChange. The last State stays readable.
func (k *Keeper) Close() {
	k.cancel()
	<-k.done
	k.mu.Lock()
	idle := k.locksIdle
	k.mu.Unlock()
	if idle != nil {
		<-idle
	}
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
	start, old, touched, whole := k.start, k.state, k.touched, k.whole
	k.dirty, k.whole, k.touched = false, false, map[string]bool{}
	k.mu.Unlock()

	var d *difference
	if !whole {
		d = update(k.ctx, start, old, touched)
	}
	began := time.Now()
	var err error
	if whole = d == nil; whole {
		d, err = rediscover(k.ctx, start, old)
	}

	k.mu.Lock()
	k.failed = err != nil
	if err != nil {
		maps.Copy(k.touched, touched)
		k.whole = true
		k.mu.Unlock()
		return
	}
	if k.partial = !whole; whole {
		k.swept = began
	}
	k.state = d.next // from here on Track answers by it
	before := k.suspectsLocked(d)
	k.mu.Unlock()

	p := newProber(d.next)
	after := make(map[string]record)
	for source, r := range before {
		if k.ctx.Err() != nil {
			return
		}
		if places := d.moved.leads(d.next, source, r); len(places) > 0 {
			after[source] = p.probeAgain(source, r, places)
		}
	}

	change := k.install(d, touched, before, after)
	k.CheckLocks() // the index may have changed because of a commit
	if k.onChange != nil && k.ctx.Err() == nil {
		k.onChange(change)
	}
}

// suspectsLocked returns the records that d may have made wrong, and drops those
// of sources that are gone.
func (k *Keeper) suspectsLocked(d *difference) map[string]record {
	if d.moved.came {
		maps.DeleteFunc(k.records, func(source string, _ record) bool {
			return !k.open[source] && !d.next.hasFile(source)
		})
		return maps.Clone(k.records)
	}
	// Files were only written. That matters to a source that was tracked when one
	// of them was gone for a moment.
	out := make(map[string]record, len(k.broken))
	for source := range k.broken {
		if r, ok := k.records[source]; ok {
			out[source] = r
		} else {
			delete(k.broken, source)
		}
	}
	return out
}

// install stores the new probe results and works out what the refresh changed.
func (k *Keeper) install(d *difference, touched map[string]bool, before, after map[string]record) Change {
	k.mu.Lock()
	defer k.mu.Unlock()
	affected := map[string]bool{}
	add := func(path string) {
		if k.open[path] || d.next.hasFile(path) {
			affected[path] = true
		}
	}
	for path := range touched {
		add(path)
	}
	for _, path := range d.added {
		add(path)
	}
	if d.newFlake {
		for _, path := range d.next.Files {
			add(path)
		}
		for path := range k.open {
			add(path)
		}
	}
	if d.newLock {
		add(filepath.Join(d.next.Root, "flake.nix"))
		add(filepath.Join(d.next.realRoot, "flake.nix"))
	}
	for _, dir := range d.flakes {
		add(filepath.Join(d.next.Root, filepath.FromSlash(dir), "flake.nix"))
		add(filepath.Join(d.next.realRoot, filepath.FromSlash(dir), "flake.nix"))
	}
	for source, now := range after {
		// Track may have stored a newer answer by now.
		if was := before[source]; !now.equal(was) && k.records[source].equal(was) {
			k.recordLocked(source, now)
			affected[source] = true
		}
	}
	removed := slices.DeleteFunc(d.removed, func(path string) bool { return k.open[path] })
	return Change{State: d.next, Affected: slices.Sorted(maps.Keys(affected)), Removed: removed}
}
