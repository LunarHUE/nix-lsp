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

// endThreads ends the threads that waited for the disk. Go starts one for each
// read that blocks and keeps it, with about 50 KB of stacks and buffers.
func endThreads() {
	count, _ := runtime.ThreadCreateProfile(nil)
	if count < maxBackground { // a small workspace
		return
	}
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
