package server

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

// Servers in one process can go idle at the same time. Each must not take the threads
// that the others start to end some for threads to end too.
func TestEndThreadsAtTheSameTime(t *testing.T) {
	threads := func() int {
		count, _ := runtime.ThreadCreateProfile(nil)
		return count
	}
	var held, ended sync.WaitGroup
	held.Add(2 * maxBackground)
	for range 2 * maxBackground {
		ended.Go(func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread() // the thread stays, as after a read
			held.Done()
			held.Wait()
		})
	}
	ended.Wait()
	before := threads()
	if before < 2*maxBackground {
		t.Fatalf("got only %d threads", before)
	}

	most := before
	stop, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for {
			most = max(most, threads())
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Microsecond):
			}
		}
	}()
	var calls sync.WaitGroup
	for range 6 {
		calls.Go(endThreads)
	}
	calls.Wait()
	close(stop)
	<-watched
	// One call holds as many threads as there are, and some old ones can be busy.
	if limit := 3 * before; most > limit {
		t.Errorf("%d threads became %d, want at most %d", before, most, limit)
	}
	for deadline := time.Now().Add(10 * time.Second); threads() >= before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still %d threads of %d", threads(), before)
		}
	}
}
