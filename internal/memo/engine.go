// Package memo provides tracked query execution with automatic dependency
// recording and lazy invalidation.
package memo

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"sync"
)

// Key identifies one query value.
type Key struct {
	Kind string
	ID   string
}

// String returns a diagnostic representation of the key.
func (k Key) String() string {
	return k.Kind + ":" + k.ID
}

// QueryFunc computes a key. Dependencies are recorded automatically when the
// function reads other keys through Context.Get.
type QueryFunc func(context.Context, *Context, Key) (any, error)

// ErrCycle is returned when tracked query execution detects a dependency cycle.
var ErrCycle = errors.New("memo: dependency cycle")

// ErrNoQuery is returned for a key whose kind is neither registered nor set as
// an input.
var ErrNoQuery = errors.New("memo: no query registered")

// Engine stores input and derived query values.
type Engine struct {
	mu sync.RWMutex

	queries map[string]QueryFunc
	entries map[Key]entry
	reverse map[Key]map[Key]struct{}

	recomputes map[Key]uint64

	// parent answers for the inputs a scratch engine does not have itself.
	parent *Engine
}

type entry struct {
	value any
	// deps maps each key the query read to the version it read.
	deps  map[Key]uint64
	dirty bool
	input bool
	// version goes up each time a changed value replaces an old one.
	version uint64
}

// Context is passed to query functions and records dependency reads.
type Context struct {
	engine  *Engine
	current Key
	stack   map[Key]struct{}
	deps    map[Key]uint64
}

// Stats captures observable engine behavior for tests and diagnostics.
type Stats struct {
	Entries    int
	Recomputes map[Key]uint64
}

// New creates an empty memo engine.
func New() *Engine {
	return &Engine{
		queries:    make(map[string]QueryFunc),
		entries:    make(map[Key]entry),
		reverse:    make(map[Key]map[Key]struct{}),
		recomputes: make(map[Key]uint64),
	}
}

// Scratch returns an engine with e's queries that reads e's inputs. It stores
// everything it computes itself, so dropping it frees all of that at once. A
// scratch engine is for one short computation, because a later change to an input
// of e does not invalidate what it stored.
func (e *Engine) Scratch() *Engine {
	scratch := New()
	scratch.parent = e
	e.mu.RLock()
	defer e.mu.RUnlock()
	maps.Copy(scratch.queries, e.queries)
	return scratch
}

// Register installs a query function for kind.
func (e *Engine) Register(kind string, query QueryFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries[kind] = query
}

// SetInput stores an input value and marks transitive dependents dirty when the
// value changes.
func (e *Engine) SetInput(key Key, value any) {
	e.mu.Lock()
	defer e.mu.Unlock()

	old, ok := e.entries[key]
	if ok && !old.dirty && reflect.DeepEqual(old.value, value) {
		return
	}
	e.removeDepsLocked(key)
	e.entries[key] = entry{value: value, input: true, version: old.version + 1}
	e.markDependentsDirtyLocked(key)
}

// Forget removes every entry whose key satisfies pred, together with the reverse
// dependency edges out of those entries and their recompute counters. It is the
// engine's eviction primitive: callers use it to drop a superseded identity's
// whole subgraph (e.g. every entry keyed on an old FileID) so the entry map
// stays bounded across a long editing session instead of leaking one parse tree
// per keystroke.
//
// Eviction safety against a concurrent reader of a forgotten key. The intended
// caller is a single writer per identity (the server's diagnostics coalescer),
// so by the time a key is forgotten no live writer still computes against it —
// almost: a feature request (hover/completion) can hold a slightly older
// snapshot and read a forgotten key concurrently. That read is safe. Forget
// takes the write lock, so it never races get's map access. A reader that finds
// the entry gone either recomputes from the registered query (repopulating a
// fresh entry that is itself eligible for the next Forget) or, for a plain input
// key with no registered query, receives ErrNoQuery. It never panics and never
// returns another key's value. A recompute that races Forget may re-add an entry
// just after it is dropped; that is benign — at most one identity's worth of
// state lingers until the next supersession forgets it again.
//
// Reverse-edge bookkeeping. removeDepsLocked drops the forgotten key from the
// reverse sets of each dependency it read. The reverse set pointing *at* the
// forgotten key is left for its own dependents to clean as they are forgotten or
// recomputed; when every dependent of a forgotten key is itself forgotten (the
// whole-subgraph case), those sets drain to empty and are deleted.
func (e *Engine) Forget(pred func(key Key) bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for key := range e.entries {
		if !pred(key) {
			continue
		}
		e.removeDepsLocked(key)
		delete(e.entries, key)
		delete(e.recomputes, key)
	}
}

// Len returns the number of stored entries. It exists for eviction tests and
// diagnostics; Stats().Entries reports the same count.
func (e *Engine) Len() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.entries)
}

// Get returns key's value, recomputing it lazily when dirty.
func (e *Engine) Get(ctx context.Context, key Key) (any, error) {
	value, _, err := e.get(ctx, key, nil)
	return value, err
}

func (c *Context) Get(ctx context.Context, key Key) (any, error) {
	value, version, err := c.engine.get(ctx, key, c.stack)
	c.deps[key] = version
	return value, err
}

// Dependencies returns a snapshot of key's recorded dependencies.
func (e *Engine) Dependencies(key Key) []Key {
	e.mu.RLock()
	defer e.mu.RUnlock()

	item, ok := e.entries[key]
	if !ok {
		return nil
	}
	deps := make([]Key, 0, len(item.deps))
	for dep := range item.deps {
		deps = append(deps, dep)
	}
	return deps
}

// Stats returns a snapshot of memo counters.
func (e *Engine) Stats() Stats {
	e.mu.RLock()
	defer e.mu.RUnlock()

	recomputes := make(map[Key]uint64, len(e.recomputes))
	for key, count := range e.recomputes {
		recomputes[key] = count
	}
	return Stats{Entries: len(e.entries), Recomputes: recomputes}
}

// get returns the value of key and the version of its entry.
func (e *Engine) get(ctx context.Context, key Key, stack map[Key]struct{}) (any, uint64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if _, ok := stack[key]; ok {
		return nil, 0, fmt.Errorf("%w: %s", ErrCycle, key)
	}

	e.mu.RLock()
	item, hasEntry := e.entries[key]
	query := e.queries[key.Kind]
	if hasEntry && !item.dirty {
		e.mu.RUnlock()
		return item.value, item.version, nil
	}
	if query == nil {
		e.mu.RUnlock()
		if hasEntry {
			return item.value, item.version, nil
		}
		if e.parent != nil {
			return e.parent.get(ctx, key, nil)
		}
		return nil, 0, fmt.Errorf("%w: %s", ErrNoQuery, key.Kind)
	}
	e.mu.RUnlock()

	nextStack := cloneStack(stack)
	nextStack[key] = struct{}{}
	queryCtx := &Context{
		engine:  e,
		current: key,
		stack:   nextStack,
		deps:    make(map[Key]uint64),
	}

	value, err := query(ctx, queryCtx, key)
	if err != nil {
		return nil, 0, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	version := e.entries[key].version
	if e.entries[key].dirty {
		version++
	}
	// What the query read may have changed since. Its value is then out of date
	// already, and nothing else would mark it so.
	stale := false
	for dep, read := range queryCtx.deps {
		current, ok := e.entries[dep]
		stale = stale || ok && (current.dirty || current.version != read)
	}
	e.removeDepsLocked(key)
	e.entries[key] = entry{value: value, deps: queryCtx.deps, dirty: stale, version: version}
	for dep := range queryCtx.deps {
		if e.reverse[dep] == nil {
			e.reverse[dep] = make(map[Key]struct{})
		}
		e.reverse[dep][key] = struct{}{}
	}
	e.recomputes[key]++
	return value, version, nil
}

func (e *Engine) removeDepsLocked(key Key) {
	old, ok := e.entries[key]
	if !ok {
		return
	}
	for dep := range old.deps {
		delete(e.reverse[dep], key)
		if len(e.reverse[dep]) == 0 {
			delete(e.reverse, dep)
		}
	}
}

func (e *Engine) markDependentsDirtyLocked(key Key) {
	seen := make(map[Key]struct{})
	queue := []Key{key}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for dependent := range e.reverse[current] {
			if _, ok := seen[dependent]; ok {
				continue
			}
			seen[dependent] = struct{}{}
			item := e.entries[dependent]
			item.dirty = true
			e.entries[dependent] = item
			queue = append(queue, dependent)
		}
	}
}

func cloneStack(stack map[Key]struct{}) map[Key]struct{} {
	cloned := make(map[Key]struct{}, len(stack)+1)
	for key := range stack {
		cloned[key] = struct{}{}
	}
	return cloned
}
