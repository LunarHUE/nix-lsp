// Package nixcmdtest stands in for the Nix programs in tests.
package nixcmdtest

import (
	"context"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
)

// Runner records every command and answers with Reply. Without a Reply every
// command succeeds and prints nothing.
type Runner struct {
	Reply func(ctx context.Context, c nixcmd.Command) (stdout string, err error)

	mu   sync.Mutex
	runs []nixcmd.Command
}

// Run implements nixcmd.Runner.
func (r *Runner) Run(ctx context.Context, c nixcmd.Command) (string, error) {
	r.mu.Lock()
	r.runs = append(r.runs, c)
	r.mu.Unlock()
	if r.Reply == nil {
		return "", nil
	}
	return r.Reply(ctx, c)
}

// Runs returns the commands so far.
func (r *Runner) Runs() []nixcmd.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]nixcmd.Command(nil), r.runs...)
}
