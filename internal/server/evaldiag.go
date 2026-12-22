package server

import (
	"bytes"
	"cmp"
	"context"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// evalProblem is an evaluation error and the line it is shown on.
type evalProblem struct {
	err  *eval.Error
	host eval.Host
	path string
	// line is the line number when it was evaluated, and text the line itself, to
	// find it again while the user edits the file.
	line       int
	text       []byte
	start, end int // bytes in the line
}

// locate picks the line for an evaluation error: the position nix gave, else the
// place that sets the option it is about, else the configuration in flake.nix.
func (ev *evaluation) locate(host eval.Host, failure *eval.Error) *evalProblem {
	snap := ev.h.session.Snapshot()
	file := snap.spelled(failure.File)
	if !inWorkspace(snap.Disk, file) {
		file = "" // nothing is shown in such a file, for example one with JSON
	}
	p := &evalProblem{err: failure, host: host, path: file}
	if file != "" && failure.Line > 0 && p.at(failure.Line-1, max(failure.Column-1, 0), -1) {
		return p
	}
	if len(failure.Option) > 0 {
		var files []string
		if file != "" {
			files = []string{file}
		} else if snap.Disk != nil {
			files = snap.Disk.Files
		}
		best := 0
		name := []byte(failure.Option[len(failure.Option)-1])
		for _, path := range files {
			content, err := vfs.ReadRegular(path)
			if err != nil || file == "" && !bytes.Contains(content, name) {
				continue
			}
			r, score := eval.Locate(content, failure.Option)
			if score <= best {
				continue
			}
			index := textpos.NewIndex(content)
			line := index.OffsetAt(syntax.Position{Line: r.Start.Line})
			start, end := index.OffsetAt(r.Start)-line, -1
			if r.End.Line == r.Start.Line {
				end = index.OffsetAt(r.End) - line
			}
			found := *p
			if found.path = path; found.at(r.Start.Line, start, end) {
				best, *p = score, found
			}
		}
		if best > 0 {
			return p
		}
	}
	if file != "" && p.at(0, 0, -1) {
		return p
	}
	p.path = filepath.Join(ev.root, "flake.nix")
	content, _ := vfs.ReadRegular(p.path)
	line := 0
	if r, score := eval.Locate(content, []string{host.Kind, host.Name}); score > 0 {
		line = r.Start.Line
	}
	p.at(line, 0, -1)
	return p
}

// at puts the problem on a line of p.path as it is on disk, from one byte to
// another. It leaves out the space around the line. end -1 is the end of the line.
func (p *evalProblem) at(line, start, end int) bool {
	content, err := vfs.ReadRegular(p.path)
	if err != nil {
		return false
	}
	lines := bytes.Split(content, []byte("\n"))
	if line >= len(lines) {
		return false
	}
	text := lines[line]
	last := len(bytes.TrimRight(text, " \t\r"))
	first := len(text) - len(bytes.TrimLeft(text, " \t"))
	if end < 0 || end > last {
		end = last
	}
	if start = max(start, first); start >= end {
		start = min(first, end)
	}
	p.line, p.text, p.start, p.end = line, bytes.Clone(text), start, end
	return true
}

// diagnostic returns the problem for the present content of its file. It is gone
// when its line has changed.
func (p *evalProblem) diagnostic(content []byte) (syntax.Diagnostic, bool) {
	lines := bytes.Split(content, []byte("\n"))
	line := -1
	for far := 0; far < len(lines) && line < 0; far++ {
		for _, at := range []int{p.line - far, p.line + far} {
			if at >= 0 && at < len(lines) && bytes.Equal(bytes.TrimSuffix(lines[at], []byte("\r")), bytes.TrimSuffix(p.text, []byte("\r"))) {
				line = at
				break
			}
		}
	}
	if line < 0 {
		return syntax.Diagnostic{}, false
	}
	message := cmp.Or(p.host.Name, "The flake") + " does not evaluate: " + p.err.Message
	at := textpos.NewIndex(p.text).RangeAt(p.start, p.end)
	at.Start.Line, at.End.Line = line, line
	return syntax.Diagnostic{Message: message, Code: codes.CodeEvalError, Severity: syntax.SeverityError, Range: at}, true
}

// setProblem replaces the evaluation error in the state that diagnostics come
// from. It does nothing after ctx, so an update that was replaced cannot undo what
// a newer one found.
func (ev *evaluation) setProblem(ctx context.Context, p *evalProblem) {
	ev.h.session.Update(func(next *Snapshot) []string {
		if ctx.Err() != nil {
			return nil
		}
		var paths []string
		for _, shown := range []*evalProblem{next.Eval, p} {
			if shown != nil {
				paths = append(paths, shown.path)
			}
		}
		next.Eval = p
		return paths
	})
}

// trace is everything nix said about the present error.
func (ev *evaluation) trace() string {
	p := ev.h.session.Snapshot().Eval
	if p == nil {
		return ""
	}
	return strings.TrimSpace(cmp.Or(p.err.Trace, p.err.Message))
}
