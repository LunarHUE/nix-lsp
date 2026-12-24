package dataset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andybalholm/brotli"
)

// These tests run in synctest bubbles: time is fake, so TTLs, timeouts and
// retries take no real time, and a bubble fails if a goroutine outlives Close.

// names is a toy dataset: a JSON object whose keys are the entries.
type names map[string]int

func (n names) Len() int { return len(n) }

func (n names) Bytes() []byte {
	data, _ := json.Marshal(n)
	return data
}

func parseNames(data []byte) (names, error) {
	var n names
	err := json.Unmarshal(data, &n)
	return n, err
}

func testSpec() Spec[names] {
	return Spec[names]{
		Kind: "toy", Version: 3, Min: 2, MaxBytes: 1000, TTL: 24 * time.Hour, Timeout: time.Minute,
		Decode: func(r io.Reader) (names, error) {
			data, err := io.ReadAll(r)
			if err != nil {
				return nil, err
			}
			return parseNames(data)
		},
		Restore: parseNames,
	}
}

const (
	goodBody  = `{"git":1,"hello":2}`
	newerBody = `{"git":1,"hello":2,"htop":3}`
)

// source is a fake fetcher whose answer a test changes between attempts.
type source struct {
	calls atomic.Int32
	open  atomic.Pointer[Fetcher]
}

func (f *source) set(open Fetcher) { f.open.Store(&open) }

func (f *source) serve(body string) {
	f.set(func(context.Context, string, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(body)), nil
	})
}

func (f *source) fail() {
	f.set(func(context.Context, string, string) (io.ReadCloser, error) {
		return nil, errors.New("offline")
	})
}

func (f *source) fetch(ctx context.Context, channel, kind string) (io.ReadCloser, error) {
	f.calls.Add(1)
	return (*f.open.Load())(ctx, channel, kind)
}

// cutReader yields its text and then fails like a dropped connection.
type cutReader struct{ r io.Reader }

func (c cutReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func newTestStore(t *testing.T, dir string, src *source) *Store[names] {
	t.Helper()
	s := New(testSpec(), src.fetch, dir, func() {})
	s.Snapshot() // ask at once, so that Want starts loading
	return s
}

func wantLen(t *testing.T, s *Store[names], want int) {
	t.Helper()
	got := 0
	if snap := s.Snapshot(); snap != nil {
		got = snap.Index.Len()
	}
	if got != want {
		t.Fatalf("snapshot has %d entries, want %d", got, want)
	}
}

// writeRaw puts data where the cache for channel lives.
func writeRaw(t *testing.T, dir, channel, data string) string {
	t.Helper()
	path := filepath.Join(dir, "toy", channel+".cache")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func headerLine(channel string, version int, fetched time.Time) string {
	h, _ := json.Marshal(header{Channel: channel, Version: version, Fetched: fetched})
	return string(h) + "\n"
}

var badDownloads = map[string]Fetcher{
	"html with status 200": bodyFetcher("<html>sign in to the network</html>"),
	"open brace":           bodyFetcher("{"),
	"null":                 bodyFetcher("null"),
	"empty object":         bodyFetcher("{}"),
	"empty body":           bodyFetcher(""),
	"trailing garbage":     bodyFetcher(newerBody + "x"),
	"too few entries":      bodyFetcher(`{"git":1}`),
	"oversized":            bodyFetcher(newerBody + strings.Repeat(" ", 1000)),
	"cut stream": func(context.Context, string, string) (io.ReadCloser, error) {
		return io.NopCloser(cutReader{strings.NewReader(newerBody)}), nil
	},
	"offline": func(context.Context, string, string) (io.ReadCloser, error) {
		return nil, errors.New("offline")
	},
	"hangs until the timeout": func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	},
}

func bodyFetcher(body string) Fetcher {
	return func(context.Context, string, string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(body)), nil
	}
}

// A failed refresh must leave the old cache bytes and the old snapshot in place
// and try again by itself.
func TestBadDownloadKeepsStaleCopy(t *testing.T) {
	for name, bad := range badDownloads {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				path := writeRaw(t, dir, "a", headerLine("a", 3, time.Now().Add(-48*time.Hour))+goodBody)
				before, _ := os.ReadFile(path)

				src := &source{}
				src.set(bad)
				s := newTestStore(t, dir, src)
				defer s.Close()
				s.Want(ID{Channel: "a", Exact: true})
				time.Sleep(testSpec().Timeout + time.Second)
				synctest.Wait()

				if src.calls.Load() == 0 {
					t.Fatal("a stale cache was not refreshed")
				}
				wantLen(t, s, 2)
				if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
					t.Errorf("cache changed to %q", after)
				}

				src.serve(newerBody)
				time.Sleep(retryMax)
				synctest.Wait()
				wantLen(t, s, 3)
				if after, _ := os.ReadFile(path); !strings.HasSuffix(string(after), newerBody) {
					t.Errorf("cache after recovery = %q", after)
				}
			})
		})
	}
}

// With no cache, a failed first start must recover without a restart.
func TestFirstStartRecovers(t *testing.T) {
	for name, bad := range badDownloads {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				src := &source{}
				src.set(bad)
				s := newTestStore(t, dir, src)
				defer s.Close()
				s.Want(ID{Channel: "a"})
				time.Sleep(testSpec().Timeout + time.Second)
				synctest.Wait()
				if s.Snapshot() != nil {
					t.Fatal("published a bad download")
				}
				if _, err := os.Stat(filepath.Join(dir, "toy", "a.cache")); err == nil {
					t.Fatal("cached a bad download")
				}
				src.serve(goodBody)
				time.Sleep(retryMax)
				synctest.Wait()
				wantLen(t, s, 2)
			})
		})
	}
}

func TestRetriesBackOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.fail()
		s := newTestStore(t, t.TempDir(), src)
		defer s.Close()
		s.Want(ID{Channel: "a"})
		synctest.Wait()
		for i, step := range []time.Duration{0, retryMin, 2 * retryMin, 4 * retryMin} {
			time.Sleep(step)
			synctest.Wait()
			if got := src.calls.Load(); got != int32(i+1) {
				t.Fatalf("after wait %d: %d attempts, want %d", i, got, i+1)
			}
		}
		// The wait stops growing at retryMax.
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		calls := src.calls.Load()
		time.Sleep(retryMax)
		synctest.Wait()
		if got := src.calls.Load(); got != calls+1 {
			t.Errorf("%d attempts in the last hour, want 1", got-calls)
		}
	})
}

// A cache file that is not a complete, current dataset for the channel is a miss.
func TestBadCacheIsAMiss(t *testing.T) {
	now := func() time.Time { return time.Now().Add(-time.Minute) }
	for name, content := range map[string]func() string{
		"no header":        func() string { return goodBody },
		"empty file":       func() string { return "" },
		"header only":      func() string { return headerLine("a", 3, now()) },
		"corrupt body":     func() string { return headerLine("a", 3, now()) + goodBody[:9] },
		"null body":        func() string { return headerLine("a", 3, now()) + "null" },
		"empty body":       func() string { return headerLine("a", 3, now()) + "{}" },
		"too few entries":  func() string { return headerLine("a", 3, now()) + `{"git":1}` },
		"old format":       func() string { return headerLine("a", 2, now()) + goodBody },
		"another channel":  func() string { return headerLine("b", 3, now()) + goodBody },
		"from the future":  func() string { return headerLine("a", 3, time.Now().Add(time.Hour)) + goodBody },
		"no download time": func() string { return `{"channel":"a","version":3}` + "\n" + goodBody },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				writeRaw(t, dir, "a", content())
				src := &source{}
				src.serve(newerBody)
				s := newTestStore(t, dir, src)
				defer s.Close()
				s.Want(ID{Channel: "a"})
				synctest.Wait()
				wantLen(t, s, 3)
			})
		})
	}
}

func TestFreshCacheNeedsNoDownloadUntilTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		src := &source{}
		src.serve(goodBody)
		first := newTestStore(t, dir, src)
		first.Want(ID{Channel: "a"})
		synctest.Wait()
		first.Close()

		time.Sleep(23 * time.Hour)
		src.serve(newerBody)
		second := newTestStore(t, dir, src)
		defer second.Close()
		second.Want(ID{Channel: "a", Exact: true})
		synctest.Wait()
		wantLen(t, second, 2)
		if got := src.calls.Load(); got != 1 {
			t.Fatalf("%d downloads, want 1", got)
		}
		if got := second.Snapshot().ID; got != (ID{Channel: "a", Exact: true}) {
			t.Errorf("ID = %+v", got)
		}

		time.Sleep(time.Hour)
		synctest.Wait()
		wantLen(t, second, 3)
	})
}

func TestUnusableCacheDirStillLoads(t *testing.T) {
	for _, name := range []string{"no directory", "not writable"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := ""
				if name == "not writable" {
					// A regular file where the directory should be fails for root too.
					dir = filepath.Join(t.TempDir(), "file")
					if err := os.WriteFile(dir, nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				src := &source{}
				src.serve(goodBody)
				s := newTestStore(t, dir, src)
				defer s.Close()
				s.Want(ID{Channel: "a"})
				synctest.Wait()
				wantLen(t, s, 2)
			})
		})
	}
}

// A result for a channel nobody wants any more must not replace the new one.
func TestChannelChangeMidDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var changes atomic.Int32
		fetch := func(_ context.Context, channel, _ string) (io.ReadCloser, error) {
			if channel == "old" {
				<-release // ignores cancellation, the worst case
				return io.NopCloser(strings.NewReader(newerBody)), nil
			}
			return io.NopCloser(strings.NewReader(goodBody)), nil
		}
		s := New(testSpec(), fetch, t.TempDir(), func() { changes.Add(1) })
		defer s.Close()
		s.Snapshot()
		s.Want(ID{Channel: "old", Exact: true})
		synctest.Wait()
		s.Want(ID{Channel: "new", Exact: true})
		synctest.Wait()
		if changes.Load() != 0 {
			t.Fatal("snapshot published while the old download still runs")
		}
		close(release)
		synctest.Wait()
		if got := s.Snapshot(); got == nil || got.ID.Channel != "new" || got.Index.Len() != 2 {
			t.Fatalf("snapshot = %+v, want the new channel", got)
		}
		if got := changes.Load(); got != 1 {
			t.Errorf("changed called %d times, want 1", got)
		}
	})
}

func TestChannelChangeDropsSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.serve(goodBody)
		var changes atomic.Int32
		s := New(testSpec(), src.fetch, t.TempDir(), func() { changes.Add(1) })
		defer s.Close()
		s.Snapshot()
		s.Want(ID{Channel: "a", Exact: true})
		synctest.Wait()

		// The same channel again is no work.
		s.Want(ID{Channel: "a", Exact: true})
		synctest.Wait()
		if changes.Load() != 1 || src.calls.Load() != 1 {
			t.Fatalf("repeated Want: %d changes, %d downloads, want 1 and 1", changes.Load(), src.calls.Load())
		}

		// Losing the lock relabels the data without a reload.
		s.Want(ID{Channel: "a"})
		if s.Snapshot().ID.Exact || changes.Load() != 2 || src.calls.Load() != 1 {
			t.Fatalf("relabel: %+v, %d changes, %d downloads", s.Snapshot().ID, changes.Load(), src.calls.Load())
		}

		src.fail()
		s.Want(ID{Channel: "b", Exact: true})
		if s.Snapshot() != nil || changes.Load() != 3 {
			t.Fatalf("snapshot of the old channel survived, %d changes", changes.Load())
		}
	})
}

func TestCloseMidDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(func(ctx context.Context, _, _ string) (io.ReadCloser, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		dir := t.TempDir()
		s := newTestStore(t, dir, src)
		s.Want(ID{Channel: "a"})
		synctest.Wait()
		start := time.Now()
		s.Close()
		s.Close()
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Close waited %v", waited)
		}
		s.Want(ID{Channel: "b"})
		s.WantFile("ignored")
		synctest.Wait()
		if s.Snapshot() != nil || src.calls.Load() != 1 {
			t.Error("the store worked after Close")
		}
		// synctest fails the test here if a goroutine is left.
	})
}

// endless never reaches EOF and never blocks, like a decoder in a long body.
type endless struct{}

func (endless) Read(p []byte) (int, error) { return copy(p, " "), nil }

func TestCloseStopsReading(t *testing.T) {
	spec := testSpec()
	spec.MaxBytes = 1 << 62
	spec.Decode = func(r io.Reader) (names, error) {
		_, err := io.Copy(io.Discard, r)
		return nil, err
	}
	started := make(chan struct{})
	s := New(spec, func(context.Context, string, string) (io.ReadCloser, error) {
		close(started)
		return io.NopCloser(endless{}), nil
	}, "", func() {})
	s.Want(ID{Channel: "a"})
	s.Snapshot()
	<-started
	s.Close()
}

// Choosing a channel is free. The first Snapshot loads it, and already returns the
// cached copy.
func TestNothingLoadsUntilAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		writeRaw(t, dir, "cached", headerLine("cached", 3, time.Now())+goodBody)
		src := &source{}
		src.serve(newerBody)
		cachedSeen := make(chan struct{})
		s := New(testSpec(), func(ctx context.Context, channel, kind string) (io.ReadCloser, error) {
			body, err := src.fetch(ctx, channel, kind)
			<-cachedSeen
			return body, err
		}, dir, func() {})
		defer s.Close()
		s.Want(ID{Channel: "a"})
		s.Want(ID{Channel: "b"})
		s.WantFile("missing")
		s.Want(ID{Channel: "cached"})
		time.Sleep(48 * time.Hour)
		synctest.Wait()
		if src.calls.Load() != 0 {
			t.Fatalf("%d downloads before anyone asked", src.calls.Load())
		}
		wantLen(t, s, 2) // the cached copy, without waiting for the refresh it needs
		close(cachedSeen)
		synctest.Wait()
		wantLen(t, s, 3)
	})
}

// A question that comes before the project's channel is known still counts.
func TestAskedBeforeWant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.serve(goodBody)
		var changes atomic.Int32
		s := New(testSpec(), src.fetch, "", func() { changes.Add(1) })
		defer s.Close()
		if s.Snapshot() != nil {
			t.Fatal("a snapshot of nothing")
		}
		s.Want(ID{Channel: "a"})
		synctest.Wait()
		if changes.Load() != 1 {
			t.Errorf("changed called %d times, want 1", changes.Load())
		}
	})
}

func TestWantFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.fail()
		dir := t.TempDir()
		s := newTestStore(t, dir, src)
		defer s.Close()

		path := filepath.Join(t.TempDir(), "mine.json")
		s.WantFile(path)
		if s.Snapshot() != nil {
			t.Fatal("published a missing file")
		}
		synctest.Wait()
		// One entry is enough for a file the user chose.
		if err := os.WriteFile(path, []byte(`{"git":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(retryMin)
		synctest.Wait()
		wantLen(t, s, 1)
		if got := s.Snapshot().ID; got != (ID{Exact: true}) {
			t.Errorf("ID = %+v", got)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 || src.calls.Load() != 0 {
			t.Errorf("a user file touched the cache or the network: %v, %d", entries, src.calls.Load())
		}
	})
}

func TestSweepRemovesOldTemporaryFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Dir(writeRaw(t, dir, "a", headerLine("a", 3, time.Now())+goodBody))
		for name, age := range map[string]time.Duration{"dataset-1.tmp": 2 * time.Hour, "dataset-2.tmp": time.Minute} {
			path := filepath.Join(sub, name)
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, time.Time{}, time.Now().Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
		src := &source{}
		src.fail()
		s := newTestStore(t, dir, src)
		defer s.Close()
		s.Want(ID{Channel: "a"})
		synctest.Wait()
		left, _ := filepath.Glob(filepath.Join(sub, "*.tmp"))
		if len(left) != 1 || filepath.Base(left[0]) != "dataset-2.tmp" {
			t.Errorf("temporary files left = %v, want only the young one", left)
		}
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChannelsFetcher(t *testing.T) {
	var packed bytes.Buffer
	w := brotli.NewWriter(&packed)
	io.WriteString(w, goodBody)
	w.Close()

	status := http.StatusOK
	var url string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		url = r.URL.String()
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(bytes.NewReader(packed.Bytes()))}, nil
	})}
	body, err := Channels(client)(t.Context(), "nixos-25.05", "options")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	if err != nil || string(got) != goodBody {
		t.Errorf("body = %q, %v", got, err)
	}
	if want := "https://channels.nixos.org/nixos-25.05/options.json.br"; url != want {
		t.Errorf("url = %q, want %q", url, want)
	}
	status = http.StatusNotFound
	if _, err := Channels(client)(t.Context(), "nixos-1.0", "options"); err == nil {
		t.Error("status 404 is not an error")
	}
}

// A new choice while Wait waits must not end it with the old one's fate.
func TestWaitFollowsTheChoice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.set(func(ctx context.Context, channel, _ string) (io.ReadCloser, error) {
			if channel == "old" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			time.Sleep(time.Second)
			return io.NopCloser(strings.NewReader(goodBody)), nil
		})
		s := New(testSpec(), src.fetch, t.TempDir(), func() {})
		defer s.Close()
		if snap, err := s.Wait(t.Context()); snap != nil || err != nil {
			t.Fatalf("Wait without a choice = %v, %v", snap, err)
		}
		s.Want(ID{Channel: "old"})
		time.AfterFunc(time.Second, func() { s.Want(ID{Channel: "new"}) })
		snap, err := s.Wait(t.Context())
		if err != nil || snap == nil || snap.ID.Channel != "new" {
			t.Fatalf("Wait = %+v, %v; want the new channel", snap, err)
		}
	})
}

func TestWaitEndsWithTheFirstFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		src := &source{}
		src.fail()
		s := New(testSpec(), src.fetch, t.TempDir(), func() {})
		defer s.Close()
		s.Want(ID{Channel: "c"})
		if snap, err := s.Wait(t.Context()); snap != nil || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Wait = %v, %v; want ErrUnavailable", snap, err)
		}
		src.serve(goodBody)
		time.Sleep(retryMin + time.Second)
		if snap, err := s.Wait(t.Context()); snap == nil || err != nil {
			t.Fatalf("Wait after a retry = %v, %v", snap, err)
		}
	})
}
