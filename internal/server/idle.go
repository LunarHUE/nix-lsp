package server

import (
	"runtime"
	"runtime/debug"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// freeMemory gives back what work on many files leaves behind. An idle server
// would keep it.
func freeMemory() {
	endThreads()
	syntax.FreeMemory()
	debug.FreeOSMemory()
}

// ending is held while threads end.
var ending sync.Mutex

// maxEnded bounds how many threads one call ends, as it holds that many at once and Go
// stops the program at 10,000.
const maxEnded = 512

// endThreads ends the threads that waited for the disk. Go starts one for each
// read that blocks and keeps it, with about 50 KB of stacks and buffers.
func endThreads() {
	// Two calls at once would count the threads of each other and start as many again.
	if !ending.TryLock() {
		return
	}
	defer ending.Unlock()
	count, _ := runtime.ThreadCreateProfile(nil)
	if count < maxBackground { // a small workspace
		return
	}
	count = min(count, maxEnded)
	var locked, ended sync.WaitGroup
	locked.Add(count)
	for range count {
		ended.Go(func() {
			// A goroutine that ends without an unlock takes its thread with it. All of
			// them hold one at the same time, so each has another.
			runtime.LockOSThread()
			locked.Done()
			locked.Wait()
		})
	}
	ended.Wait()
}
