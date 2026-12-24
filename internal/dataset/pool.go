package dataset

import (
	"context"
	"sync"
	"time"
)

// Pool keeps the data of channels that only some files need. It loads a channel when
// someone asks for it, and drops it a while after the last use. It is one more Store
// for each loaded channel, so without a question it costs nothing.
type Pool[T Index] struct {
	spec   Spec[T]
	fetch  Fetcher
	dir    string
	linger time.Duration
	hooks  PoolHooks

	mu     sync.Mutex
	stores map[string]*pooled[T] // by channel
	timer  *time.Timer           // runs trim; nil while stores is empty
	closed bool
}

type pooled[T Index] struct {
	store *Store[T]
	used  time.Time
}

// PoolHooks are what a Pool calls, always without holding a lock.
type PoolHooks struct {
	// Changed runs after every change of a snapshot.
	Changed func()
	// InUse reports whether the data of a channel is still needed.
	InUse func(channel string) bool
	// Dropped runs after the Pool let go of a channel.
	Dropped func()
}

// NewPool returns an empty pool. Its first three arguments are those of New. Data
// that is not in use goes away between one and two times linger after the last use.
func NewPool[T Index](spec Spec[T], fetch Fetcher, dir string, linger time.Duration, hooks PoolHooks) *Pool[T] {
	return &Pool[T]{spec: spec, fetch: fetch, dir: dir, linger: linger, hooks: hooks, stores: map[string]*pooled[T]{}}
}

// Snapshot is Store.Snapshot for channel. The data may still be on its way.
func (p *Pool[T]) Snapshot(channel string) *Snapshot[T] {
	if store := p.store(channel); store != nil {
		return store.Snapshot()
	}
	return nil
}

// Wait is Store.Wait for channel.
func (p *Pool[T]) Wait(ctx context.Context, channel string) (*Snapshot[T], error) {
	if store := p.store(channel); store != nil {
		return store.Wait(ctx)
	}
	return nil, nil
}

// store returns the store of channel, or nil after Close.
func (p *Pool[T]) store(channel string) *Store[T] {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	have := p.stores[channel]
	if have == nil {
		have = &pooled[T]{store: New(p.spec, p.fetch, p.dir, p.hooks.Changed)}
		have.store.Want(ID{Channel: channel})
		p.stores[channel] = have
	}
	have.used = time.Now()
	if p.timer == nil {
		p.timer = time.AfterFunc(p.linger, p.trim)
	}
	return have.store
}

// Loaded is Store.Loaded for channel.
func (p *Pool[T]) Loaded(channel string) *Snapshot[T] {
	p.mu.Lock()
	defer p.mu.Unlock()
	if have := p.stores[channel]; have != nil {
		return have.store.Loaded()
	}
	return nil
}

// Drop lets go of the data of channel, because another Store has it now.
func (p *Pool[T]) Drop(channel string) {
	p.mu.Lock()
	have := p.stores[channel]
	delete(p.stores, channel)
	p.mu.Unlock()
	if have != nil {
		p.release(have.store)
	}
}

// trim drops what nobody has used for a while, and comes back while data is left.
func (p *Pool[T]) trim() {
	p.mu.Lock()
	channels := make([]string, 0, len(p.stores))
	for channel := range p.stores {
		channels = append(channels, channel)
	}
	p.mu.Unlock()

	inUse := make(map[string]bool, len(channels))
	for _, channel := range channels {
		inUse[channel] = p.hooks.InUse(channel)
	}

	p.mu.Lock()
	var idle []*Store[T]
	now := time.Now()
	for channel, have := range p.stores {
		if inUse[channel] {
			have.used = now
		} else if now.Sub(have.used) >= p.linger {
			idle = append(idle, have.store)
			// Under the same lock as the test, so nobody gets a store that is closing.
			delete(p.stores, channel)
		}
	}
	p.timer = nil
	if len(p.stores) > 0 && !p.closed {
		p.timer = time.AfterFunc(p.linger, p.trim)
	}
	p.mu.Unlock()
	for _, store := range idle {
		p.release(store)
	}
}

func (p *Pool[T]) release(store *Store[T]) {
	store.Close()
	p.hooks.Dropped()
}

// Close drops everything for good.
func (p *Pool[T]) Close() {
	p.mu.Lock()
	p.closed = true
	if p.timer != nil {
		p.timer.Stop()
	}
	stores := p.stores
	p.stores = map[string]*pooled[T]{}
	p.mu.Unlock()
	for _, have := range stores {
		have.store.Close()
	}
}
