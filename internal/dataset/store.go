// Package dataset keeps one downloaded nixpkgs dataset loaded: it picks the
// cached or downloaded copy for the wanted channel, refreshes it when it ages,
// retries when a load fails, and publishes the parsed index together with the
// channel it came from.
//
// Nothing loads before the first call to Snapshot, so a session that never asks
// for a dataset does not pay for it.
//
// A Store has one writer goroutine at a time. A body is read, decoded and
// checked before anything replaces the cache file or the published snapshot, so
// a bad response costs a retry and nothing else.
package dataset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// The first retry comes after retryMin; each further failure doubles the wait
	// up to retryMax.
	retryMin = 30 * time.Second
	retryMax = time.Hour
)

// ID says which data a snapshot holds.
type ID struct {
	// Channel is the nixpkgs channel, or "" for a file the user named.
	Channel string
	// Exact reports that the data describes the nixpkgs the project uses: its lock
	// names this channel, or the user chose the file. Only then is a missing name
	// evidence of a mistake.
	Exact bool
}

// Snapshot is one published index and its origin. It is immutable.
type Snapshot[T any] struct {
	ID    ID
	Index T
}

// Index is a parsed dataset.
type Index interface {
	// Len is the number of entries.
	Len() int
	// Bytes is the encoded index that goes into the cache file.
	Bytes() []byte
}

// Spec describes one kind of dataset.
type Spec[T Index] struct {
	// Kind names the dataset in the download URL, the cache path and log lines.
	Kind string
	// Version is the cache format version. Bump it when Restore would misread a
	// file an older binary wrote.
	Version int
	// Min is the fewest entries a downloaded or cached dataset may have. A file
	// the user names needs only one.
	Min int
	// MaxBytes limits the decompressed body.
	MaxBytes int64
	// TTL is the age at which a cached copy is downloaded again.
	TTL time.Duration
	// Timeout bounds one download attempt, decoding included.
	Timeout time.Duration
	// Decode parses a body in the published format. It must read to EOF, so that a
	// cut or padded body is an error.
	Decode func(io.Reader) (T, error)
	// Restore reads what Bytes returned. It may keep the slice.
	Restore func([]byte) (T, error)
}

// Fetcher opens the decompressed dataset of the given kind for channel.
type Fetcher func(ctx context.Context, channel, kind string) (io.ReadCloser, error)

// want is what the writer goroutine should load: a channel, or a file when path
// is set.
type want struct {
	id   ID
	path string
}

// Store holds the current snapshot of one dataset. Create it with New.
type Store[T Index] struct {
	spec    Spec[T]
	fetch   Fetcher
	dir     string
	changed func()

	snap atomic.Pointer[Snapshot[T]]

	mu     sync.Mutex
	want   want
	asked  bool               // Snapshot was called, so a want is worth loading
	cancel context.CancelFunc // stops the current writer; nil before the first one
	local  chan struct{}      // closed when the current writer has tried its local file
	tried  chan struct{}      // closed when the current writer has data or has failed once
	done   chan struct{}      // closed when the current writer has returned
	closed bool
}

// New returns a store that caches under dir, or does not cache when dir is "".
// It calls changed after every snapshot change, without holding a lock. No
// goroutine runs before the first call to Snapshot.
func New[T Index](spec Spec[T], fetch Fetcher, dir string, changed func()) *Store[T] {
	return &Store[T]{spec: spec, fetch: fetch, dir: dir, changed: changed}
}

// Snapshot returns the published snapshot, or nil when nothing usable is loaded.
// The first call starts loading what Want or WantFile chose, or makes a later
// choice load at once. It waits for the cached copy or the user's file, but never
// for a download.
func (s *Store[T]) Snapshot() *Snapshot[T] {
	if snap := s.snap.Load(); snap != nil {
		return snap
	}
	s.mu.Lock()
	s.asked = true
	if s.cancel == nil && s.want != (want{}) && !s.closed {
		s.startLocked()
	}
	local := s.local
	s.mu.Unlock()
	if local != nil {
		<-local
	}
	return s.snap.Load()
}

// ErrUnavailable is why Wait has no data: the load failed. The store tries again.
var ErrUnavailable = errors.New("the data could not be loaded")

// Wait is Snapshot, but it also waits for a download until ctx ends. It does not wait
// for the next attempt after one that failed. Without anything to load it returns nil
// and no error.
func (s *Store[T]) Wait(ctx context.Context) (*Snapshot[T], error) {
	for {
		if snap := s.Snapshot(); snap != nil {
			return snap, nil
		}
		s.mu.Lock()
		tried, closed := s.tried, s.closed
		s.mu.Unlock()
		if tried == nil || closed {
			return nil, nil
		}
		select {
		case <-tried:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		s.mu.Lock()
		same := s.tried == tried // else Want chose something else meanwhile
		s.mu.Unlock()
		if same {
			if snap := s.snap.Load(); snap != nil {
				return snap, nil
			}
			return nil, ErrUnavailable
		}
	}
}

// Loaded returns the published snapshot, or nil. It neither blocks nor starts a
// load.
func (s *Store[T]) Loaded() *Snapshot[T] { return s.snap.Load() }

// Wanted returns the ID that the next snapshot has. It is zero before the first Want.
func (s *Store[T]) Wanted() ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.want.id
}

// Want selects the channel to keep loaded. It does not block, and asking again
// for the current channel does not reload it. A new channel drops the old
// snapshot at once, because its names no longer describe the project.
func (s *Store[T]) Want(id ID) {
	s.choose(want{id: id})
}

// WantFile selects a file in the published format instead of a channel. An
// unreadable one is retried like a download.
func (s *Store[T]) WantFile(path string) {
	s.choose(want{id: ID{Exact: true}, path: path})
}

func (s *Store[T]) choose(w want) {
	s.mu.Lock()
	old := s.snap.Load()
	reload := s.want.path != w.path || s.want.id.Channel != w.id.Channel
	s.want = w
	switch {
	case reload && s.asked && !s.closed:
		s.snap.Store(nil)
		s.startLocked()
	case !reload && old != nil:
		// Same data; only its relation to the project may have changed.
		s.snap.Store(&Snapshot[T]{ID: w.id, Index: old.Index})
	}
	now := s.snap.Load()
	s.mu.Unlock()
	if old != nil && (now == nil || now.ID != old.ID) {
		s.changed()
	}
}

// Close stops the writer goroutine and waits for it. Later calls to Want do
// nothing.
func (s *Store[T]) Close() {
	s.mu.Lock()
	s.closed = true
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// startLocked replaces the writer goroutine with one that serves s.want. The new
// goroutine waits for the old one, so there is never more than one writer.
func (s *Store[T]) startLocked() {
	previous := s.done
	if s.cancel != nil {
		s.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	w, local, tried, done := s.want, make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.cancel, s.local, s.tried, s.done = cancel, local, tried, done
	go func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		s.serve(ctx, w, sync.OnceFunc(func() { close(local) }), sync.OnceFunc(func() { close(tried) }))
	}()
}

// serve keeps w loaded until ctx ends: cached copy first, then a load whenever
// one is due, with growing pauses after failures. It calls local once it has tried
// the file on this machine, and tried once it has data or a load has failed. It also
// calls both when it stops.
func (s *Store[T]) serve(ctx context.Context, w want, local, tried func()) {
	defer tried()
	defer local()
	due := time.Now()
	if w.path == "" {
		s.sweep()
		if ix, fetched, err := s.readCache(w.id.Channel); err == nil {
			s.publish(ctx, ix)
			tried()
			due = fetched.Add(s.spec.TTL)
		} else if !errors.Is(err, os.ErrNotExist) {
			s.logf("ignoring cache for %s: %v", w.id.Channel, err)
		}
		local()
	}
	retry := retryMin
	for {
		timer := time.NewTimer(time.Until(due))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		err := s.load(ctx, w)
		local()
		tried()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			s.logf("%v (next try in %v)", err, retry)
			due = time.Now().Add(retry)
			retry = min(2*retry, retryMax)
		case w.path != "":
			return
		default:
			due = time.Now().Add(s.spec.TTL)
			retry = retryMin
		}
	}
}

// load makes one attempt to read, decode, check, cache and publish w. On error
// neither the cache nor the snapshot has changed.
func (s *Store[T]) load(ctx context.Context, w want) error {
	attempt, cancel := context.WithTimeout(ctx, s.spec.Timeout)
	defer cancel()

	var body io.ReadCloser
	var err error
	least, name := s.spec.Min, w.id.Channel
	if w.path != "" {
		least, name = 1, w.path
		body, err = os.Open(w.path)
	} else {
		body, err = s.fetch(attempt, w.id.Channel, s.spec.Kind)
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer body.Close()

	ix, err := s.spec.Decode(&boundedReader{ctx: attempt, r: body, left: s.spec.MaxBytes})
	if err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	if ix.Len() < least {
		return fmt.Errorf("%s has %d entries, want at least %d", name, ix.Len(), least)
	}
	if w.path == "" && s.dir != "" {
		// The data is good even when it cannot be kept for the next start.
		if err := s.writeCache(w.id.Channel, ix.Bytes()); err != nil {
			s.logf("cache %s: %v", name, err)
		}
	}
	s.publish(ctx, ix)
	return nil
}

// publish makes ix the snapshot unless another want has replaced this writer.
// Want cancels ctx under the same lock, so a superseded result cannot land.
func (s *Store[T]) publish(ctx context.Context, ix T) {
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.snap.Store(&Snapshot[T]{ID: s.want.id, Index: ix})
	s.mu.Unlock()
	s.changed()
}

func (s *Store[T]) logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "nixls: "+s.spec.Kind+": "+format+"\n", args...)
}

// boundedReader fails once ctx ends or more than left bytes were read, so a
// decode loop stops with its download and cannot fill memory.
type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return 0, errors.New("body exceeds the size limit")
	}
	return n, err
}
