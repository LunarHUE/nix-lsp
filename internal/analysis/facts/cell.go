package facts

import (
	"context"
	"sync"
)

// Cell holds one value computed at most once from immutable inputs. Concurrent
// callers share a single computation. An error is returned to the caller that
// hit it and never kept, so a cancelled computation cannot poison the cell: a
// caller that was waiting for it computes the value itself.
type Cell[T any] struct {
	mu    sync.Mutex
	value T
	ok    bool
	busy  chan struct{} // closed when the running computation ends, else nil
}

// Get returns the value, computing it with compute if needed. It returns
// ctx.Err() as soon as ctx ends while another caller is computing.
func (c *Cell[T]) Get(ctx context.Context, compute func(context.Context) (T, error)) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		c.mu.Lock()
		if c.ok {
			defer c.mu.Unlock()
			return c.value, nil
		}
		busy := c.busy
		if busy == nil {
			c.busy = make(chan struct{})
			c.mu.Unlock()
			return c.lead(ctx, compute)
		}
		c.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
		}
	}
}

// lead runs compute as the only computation of the cell. The deferred release
// also covers a panic, so waiting callers never hang.
func (c *Cell[T]) lead(ctx context.Context, compute func(context.Context) (T, error)) (T, error) {
	var value T
	ok := false
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if ok {
			c.value, c.ok = value, true
		}
		close(c.busy)
		c.busy = nil
	}()
	value, err := compute(ctx)
	ok = err == nil
	return value, err
}
