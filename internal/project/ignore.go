package project

import (
	"bufio"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// patterns holds the files that say what git ignores, as they were before git read
// them. A nil value is a file that was missing.
type patterns struct {
	files map[string]os.FileInfo
	racy  bool // one was so new that a later write may keep its stamp
}

// changed leaves out racy, which only says that one more look is due.
func (p patterns) changed() bool {
	for file, was := range p.files {
		if now, _ := os.Stat(file); !sameStamp(was, now) {
			return true
		}
	}
	return false
}

func (p patterns) with(other patterns) patterns {
	all := patterns{map[string]os.FileInfo{}, p.racy || other.racy}
	maps.Copy(all.files, p.files)
	maps.Copy(all.files, other.files)
	return all
}

// ignorer finds the directories git ignores. One that holds a tracked file never
// counts, so most need no question. The first that does starts a git process, which
// answers all later questions too. A nil ignorer finds none.
type ignorer struct {
	ctx      context.Context
	repo     repo
	realRoot string // of the workspace
	base     string // realRoot relative to the top of the repository

	patterns patterns
	seen     map[string]bool // directories whose .gitignore was looked at
	answers  map[string]bool
	foreign  string // the last other repository found, ends in a slash
	opened   bool   // the workspace itself is ignored, so nothing else is
	err      error  // git failed, and no answer counts

	cmd     *exec.Cmd
	cancel  context.CancelFunc
	timeout *time.Timer
	in      io.WriteCloser
	out     *bufio.Reader
}

func newIgnorer(ctx context.Context, r repo, realRoot string) *ignorer {
	base, ok := relTo(r.top, realRoot)
	if r.tracked == nil || !ok {
		return nil
	}
	return &ignorer{
		ctx: ctx, repo: r, realRoot: realRoot, base: base,
		patterns: patterns{files: map[string]os.FileInfo{}}, seen: map[string]bool{}, answers: map[string]bool{},
	}
}

// ignored reports whether git ignores dir, which is below realRoot. Ask about the
// directories above it first.
func (g *ignorer) ignored(dir string) bool {
	if g == nil || g.opened || g.err != nil {
		return false
	}
	rel := path.Join(g.base, filepath.ToSlash(dir[len(g.realRoot):]))
	if g.foreign != "" && strings.HasPrefix(rel, g.foreign) {
		return false // the outer repository has no say here, and git refuses to answer
	}
	submodule := g.repo.isSubmodule(rel)
	if !submodule && !g.repo.isDir(rel) {
		if g.cmd == nil {
			g.start()
		}
		if !g.opened && g.ask(rel) {
			return true
		}
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		submodule = err == nil
	}
	if submodule {
		g.foreign = rel + "/"
	}
	return false
}

// Ignores reports whether git ignores dir. It asks git now, since dir can be one that
// holds no Nix file and is younger than s.
func (s *State) Ignores(ctx context.Context, dir string) bool {
	rel, ok := s.Rel(dir)
	if !ok || s.Root == "" {
		return false
	}
	g := newIgnorer(ctx, s.repo, s.realRoot)
	defer g.close()
	at := s.realRoot
	for name := range strings.SplitSeq(rel, "/") {
		if at = filepath.Join(at, name); at != s.realRoot && g.ignored(at) {
			return true
		}
	}
	return false
}

// LeavesOut reports whether the files in dir, a directory below the root, are no part of the
// workspace. hasGit says that dir has an entry .git. It answers for each directory on the
// way alone, and from what the last look at the whole workspace found.
func (s *State) LeavesOut(dir string, hasGit bool) bool {
	return shouldSkipDir(filepath.Base(dir)) || contains(s.ignored, dir) || hasGit && isWorktree(dir)
}

// IgnoredDirs returns the directories in the workspace that git ignores, as the last look
// at the whole workspace found them.
func (s *State) IgnoredDirs() []string { return s.ignored }

func (g *ignorer) start() {
	g.stamp(g.repo.exclude, true)
	ctx, cancel := context.WithCancel(g.ctx)
	g.cancel = cancel
	// Without -v -n, git would say nothing about a path that is not ignored. Without
	// --no-index, it would go through the whole index for each path.
	g.cmd = gitCommand(ctx, g.repo.top, "check-ignore", "--no-index", "-z", "-v", "-n", "--stdin")
	in, err := g.cmd.StdinPipe()
	if err != nil {
		g.err = err
		return
	}
	out, err := g.cmd.StdoutPipe()
	if err != nil {
		g.err = err
		return
	}
	g.in, g.out = in, bufio.NewReader(out)
	if g.err = g.cmd.Start(); g.err != nil {
		return
	}
	// A killed git can leave a child holding the pipes open.
	context.AfterFunc(ctx, func() { in.Close(); out.Close() })
	g.timeout = time.AfterFunc(gitTimeout, cancel)
	g.opened = g.base != "." && g.ask(g.base)
}

// ask reports whether git ignores rel. It asks about the directories next to rel too,
// because waiting for each answer alone is slow.
func (g *ignorer) ask(rel string) bool {
	if g.err != nil {
		return false
	}
	if answer, known := g.answers[rel]; known {
		return answer
	}
	parent := path.Dir(rel)
	for dir := parent; !g.seen[dir]; dir = path.Dir(dir) {
		g.seen[dir] = true
		// Looking for a new .gitignore in every untracked directory would make each
		// Poll slow.
		g.stamp(filepath.Join(g.repo.top, filepath.FromSlash(dir), ".gitignore"), g.repo.isDir(dir))
	}
	names := []string{rel}
	siblings, _ := os.ReadDir(filepath.Join(g.repo.top, filepath.FromSlash(parent)))
	for _, entry := range siblings {
		name := path.Join(parent, entry.Name())
		if !entry.IsDir() || name == rel || shouldSkipDir(entry.Name()) {
			continue
		}
		if !g.repo.isDir(name) && !g.repo.tracks(name) {
			names = append(names, name)
		}
	}
	if g.err = g.query(names); g.err != nil {
		g.cancel()
	}
	return g.answers[rel]
}

// query puts what git says about names in answers.
func (g *ignorer) query(names []string) error {
	g.timeout.Reset(gitTimeout)
	var text strings.Builder
	for _, name := range names {
		text.WriteString("./" + name + "\x00") // git gives a leading colon a meaning
	}
	// Git answers before it has read everything, and stops while nobody reads that.
	go func() { _, _ = io.WriteString(g.in, text.String()) }()
	for _, name := range names {
		var answer [4]string // file, line, pattern, name
		for i := range answer {
			var err error
			if answer[i], err = g.out.ReadString(0); err != nil {
				return err
			}
		}
		if answer[3] != "./"+name+"\x00" {
			return errors.New("git check-ignore: unexpected answer")
		}
		g.answers[name] = answer[0] != "\x00" && !strings.HasPrefix(answer[2], "!")
	}
	return nil
}

// stamp must come before git reads file, so that a write after that shows.
func (g *ignorer) stamp(file string, evenMissing bool) {
	info, _ := os.Stat(file)
	if info != nil || evenMissing {
		g.patterns.files[file] = info
		g.patterns.racy = g.patterns.racy || isRacy(info)
	}
}

func (g *ignorer) close() {
	if g == nil || g.cancel == nil {
		return
	}
	g.cancel()
	if g.timeout != nil {
		g.timeout.Stop()
		_ = g.cmd.Wait() // it was killed
	}
}
