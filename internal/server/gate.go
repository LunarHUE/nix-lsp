package server

import (
	"context"
	"runtime"
	"runtime/debug"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// largeFile is the size in bytes from which a closed file is analyzed alone. A
// tree takes many times the space of its source, and so does the garbage that
// other files would leave beside it before the collector runs.
const largeFile = 512 << 10

// gate limits how many closed files are analyzed at a time. Reading them comes
// before it, because that is mostly waiting for the disk.
type gate struct {
	turns chan struct{} // one per file that may be analyzed at a time
	alone chan struct{} // holds one value while a file collects every turn
}

func newGate(turns int) *gate {
	return &gate{turns: make(chan struct{}, turns), alone: make(chan struct{}, 1)}
}

var closedFiles = newGate(runtime.GOMAXPROCS(0))

// enter waits until a file of size bytes may be analyzed. The caller calls leave
// once it has dropped everything it derived from the file.
func (g *gate) enter(ctx context.Context, size int) (leave func(), err error) {
	need, taken := 1, 0
	if size >= largeFile {
		// Two files that each hold some of the turns would wait for each other.
		select {
		case g.alone <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-g.alone }()
		need = cap(g.turns)
	}
	leave = func() {
		for ; taken > 0; taken-- {
			<-g.turns
		}
	}
	for ; taken < need; taken++ {
		select {
		case g.turns <- struct{}{}:
		case <-ctx.Done():
			leave()
			return nil, ctx.Err()
		}
	}
	if size >= largeFile {
		// The garbage of the files before it would add to the peak.
		debug.FreeOSMemory()
	}
	return leave, nil
}

// read returns the content of a closed file once it may be analyzed. A large file
// waits before the read, so that the files that wait hold little.
func (g *gate) read(ctx context.Context, path string) (content []byte, leave func(), err error) {
	content, err = vfs.ReadRegularAfter(path, func(size int64) (err error) {
		if size >= largeFile {
			leave, err = g.enter(ctx, int(size))
		}
		return err
	})
	if err == nil && leave == nil {
		leave, err = g.enter(ctx, len(content))
	}
	if err != nil && leave != nil {
		leave()
	}
	return content, leave, err
}
