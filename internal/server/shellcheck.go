package server

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
	"github.com/wesleybaldwin/nix-lsp/internal/format"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// shellcheck.go shows what ShellCheck finds in the scripts of open files.
//
// The results are in the snapshot, by the text of the script. So the diagnostics stay
// a pure function of the snapshot, a result can only show at the text it is for, and
// an edit outside a script keeps its findings. A compute publishes what it has. Then
// checkShell runs ShellCheck for the scripts without a result and marks the file.

const (
	shellTimeout = 10 * time.Second
	// shellDelay is how long after a compute the scripts of an edited file are checked.
	shellDelay = 400 * time.Millisecond
	// maxShellRuns bounds the ShellCheck processes. One takes some 15 ms.
	maxShellRuns = 2
	// maxShellResults is how many scripts keep their result when they are gone from
	// the file, so that undo finds it.
	maxShellResults = 500
)

// shellResults is what ShellCheck said, by the text of the script. It never changes.
type shellResults map[string][]shellcode.Problem

// shellState is what the handler needs to run ShellCheck.
type shellState struct {
	available bool // set before initialize, then read-only
	runner    nixcmd.Runner
	// find returns the program for the file at path, or "" when there is none.
	find  func(path string) string
	delay time.Duration
	turns chan struct{} // one per process that may run

	mu   sync.Mutex
	jobs map[string]*shellJob // of the open files that were checked, by path
}

type shellJob struct {
	texts  []string
	cancel context.CancelFunc
	done   bool
}

func newShellState(h *Handler) shellState {
	return shellState{
		runner: nixcmd.Exec{},
		find: func(path string) string {
			return format.Installed("shellcheck", os.Getenv("PATH"), h.formatter.roots(path))
		},
		delay: shellDelay,
		turns: make(chan struct{}, maxShellRuns),
		jobs:  map[string]*shellJob{},
	}
}

// EnableShellCheck lets the server run the shellcheck on the PATH. Call it before
// initialize.
func (h *Handler) EnableShellCheck() {
	h.shell.available = true
	h.setShellCheck(true)
}

// readShellCheck takes nixls.shellcheck.enable from settings, if it is there.
func (h *Handler) readShellCheck(settings json.RawMessage) {
	var decoded struct {
		ShellCheck struct {
			Enable *bool `json:"enable"`
		} `json:"shellcheck"`
	}
	if json.Unmarshal(settings, &decoded) == nil && decoded.ShellCheck.Enable != nil {
		h.setShellCheck(*decoded.ShellCheck.Enable)
	}
}

func (h *Handler) setShellCheck(on bool) {
	on = on && h.shell.available
	h.session.Update(func(next *Snapshot) []string {
		if on == (next.Shell != nil) {
			return nil
		}
		next.Shell = nil
		if on {
			next.Shell = shellResults{}
		}
		return slices.Collect(maps.Keys(next.Open))
	})
}

// shellDiagnostics returns what is known about scripts and no comment silences.
func shellDiagnostics(tree *syntax.Tree, scripts []*shellcode.Script, known shellResults, rules ignore.Rules) []syntax.Diagnostic {
	var diagnostics []syntax.Diagnostic
	for _, s := range scripts {
		found := diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, s.Findings(known[s.Text]))
		for _, d := range found {
			silenced := slices.ContainsFunc(s.Lines(), func(line int) bool {
				above := d.Diagnostic
				above.Range.Start.Line = line
				return rules.Silences(above)
			})
			if !silenced {
				diagnostics = append(diagnostics, d.Diagnostic)
			}
		}
	}
	return diagnostics
}

// checkShell checks the scripts of the open file at path in the background, unless
// that is already happening. known are the results the file was shown with.
func (h *Handler) checkShell(path string, texts []string, known shellResults) {
	s := &h.shell
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.jobs[path]
	if last != nil && !last.done && slices.Equal(last.texts, texts) {
		return
	}
	if last != nil {
		last.cancel()
	}
	if len(known.missing(texts)) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(h.session.ctx)
	job := &shellJob{texts: texts, cancel: cancel}
	s.jobs[path] = job
	var delay time.Duration
	if last != nil {
		delay = s.delay
	}
	h.session.Go(func(context.Context) {
		defer func() {
			cancel()
			s.mu.Lock()
			defer s.mu.Unlock()
			job.done = true
		}()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
		program := s.find(path)
		if program == "" {
			return
		}
		found := s.run(ctx, program, h.session.Snapshot().Shell.missing(texts))
		h.session.Update(func(next *Snapshot) []string {
			if next.Shell == nil || ctx.Err() != nil {
				return nil
			}
			next.Shell = next.Shell.with(found, texts)
			return []string{path}
		})
	})
}

// stop ends the check of the file at path, which is closed or no longer checked.
func (s *shellState) stop(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job := s.jobs[path]; job != nil {
		job.cancel()
		delete(s.jobs, path)
	}
}

// run checks each text. A script that ShellCheck cannot handle has no problems, so
// it is not tried again.
func (s *shellState) run(ctx context.Context, program string, texts []string) shellResults {
	found := shellResults{}
	var mu sync.Mutex
	var running sync.WaitGroup
	for _, text := range texts {
		select {
		case s.turns <- struct{}{}:
		case <-ctx.Done():
			continue
		}
		running.Go(func() {
			defer func() { <-s.turns }()
			limited, cancel := context.WithTimeout(ctx, shellTimeout)
			defer cancel()
			out, err := s.runner.Run(limited, nixcmd.ShellCheck(program, text))
			var problems []shellcode.Problem
			if err == nil {
				problems, err = shellcode.Parse(out)
			}
			if err != nil && ctx.Err() == nil {
				log.Printf("nixls: shellcheck: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			found[text] = problems
		})
	}
	running.Wait()
	return found
}

// missing returns the texts without a result, each once.
func (r shellResults) missing(texts []string) []string {
	var missing []string
	for _, text := range texts {
		if _, ok := r[text]; !ok && !slices.Contains(missing, text) {
			missing = append(missing, text)
		}
	}
	return missing
}

// with returns r with found added. When that is too much, it keeps only the texts of
// the present file. Another open file is then checked again when it changes.
func (r shellResults) with(found shellResults, texts []string) shellResults {
	next := maps.Clone(r)
	if len(r)+len(found) > maxShellResults {
		clear(next)
		for _, text := range texts {
			if problems, ok := r[text]; ok {
				next[text] = problems
			}
		}
	}
	maps.Copy(next, found)
	return next
}
