package project

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
)

// maxLinks is how many symlinks one path may go through, as in the kernel.
const maxLinks = 40

// prober finds out where imports lead, judged by one State. It remembers every
// directory it resolves, so use a new one whenever the disk may have changed.
type prober struct {
	state  *State // nil before the first discovery
	places map[string]place
}

// place is a path inside the repository after following symlinks. Until the
// walk ends, git is Tracked while every symlink so far is tracked.
type place struct {
	rel string // relative to the repository's top, "." for the top itself
	git imports.GitStatus
}

func newProber(state *State) *prober {
	return &prober{state: state, places: map[string]place{}}
}

// probe resolves refs as Nix does when it evaluates source.
func (p *prober) probe(source string, refs []imports.Ref) []imports.Import {
	base := sourceBase(source)
	// Nobody wants git to track what a file in an ignored directory needs.
	ignored := p.state != nil && p.state.inIgnored(source)
	found := make([]imports.Import, len(refs))
	for i, ref := range refs {
		found[i] = imports.Import{Ref: ref, Target: p.target(filepath.Join(base, filepath.FromSlash(ref.Literal)))}
		if ignored && found[i].Git == imports.Untracked {
			found[i].Git = imports.GitUnknown
		}
	}
	return found
}

// sourceBase returns the directory source's relative paths start from. Nix
// follows a source that is itself a symlink, but keeps symlinked directories on
// the way to it as written.
func sourceBase(source string) string {
	for range maxLinks {
		link, err := os.Readlink(source)
		if err != nil {
			break
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(source), link)
		}
		source = link
	}
	return filepath.Dir(source)
}

func (p *prober) target(path string) imports.Target {
	info, err := os.Lstat(path)
	regular := err == nil && info.Mode().IsRegular()
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(path)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return imports.Target{Path: path, Exists: imports.Missing, Generated: isFile(path + ".in")}
	case err != nil:
		return imports.Target{Path: path}
	}
	target := imports.Target{Path: path, Exists: imports.Present, Regular: regular}
	if file := filepath.Join(path, "default.nix"); info.IsDir() && fileExists(file) {
		target.Path, target.ViaDefault = file, true
	}
	target.Git = p.status(target.Path)
	return target
}

func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// status reports whether git tracks the existing file or directory at path,
// along with every symlink on the way to it.
func (p *prober) status(path string) imports.GitStatus {
	rel, ok := p.inRepo(path)
	if !ok {
		return imports.GitUnknown
	}
	at := p.follow(place{".", imports.Tracked}, rel, maxLinks)
	if at.git != imports.Tracked {
		return at.git
	}
	if !p.state.repo.tracks(at.rel) && !p.state.repo.isDir(at.rel) {
		return imports.Untracked
	}
	return imports.Tracked
}

// inRepo returns path relative to the repository's top. Symlinks below the top
// stay as written.
func (p *prober) inRepo(path string) (string, bool) {
	if p.state == nil || p.state.repo.tracked == nil {
		return "", false
	}
	top := p.state.repo.top
	if rel, ok := p.state.Rel(path); ok {
		path = filepath.Join(p.state.realRoot, filepath.FromSlash(rel))
	} else if _, ok := relTo(top, path); !ok {
		// Above a root that was opened through a symlink.
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", false
		}
		path = filepath.Join(dir, filepath.Base(path))
	}
	return relTo(top, path)
}

// follow walks name, a slash-separated relative path, from at. It stops at the
// first place git has no Tracked answer for.
func (p *prober) follow(at place, name string, links int) place {
	for _, part := range strings.Split(name, "/") {
		switch {
		case at.git != imports.Tracked:
			return at
		case part == "" || part == ".":
		case part == "..":
			if at.rel == "." {
				return place{git: imports.GitUnknown} // leaves the repository
			}
			at.rel = path.Dir(at.rel)
		default:
			at = p.step(at.rel, part, links)
		}
	}
	return at
}

func (p *prober) step(dir, name string, links int) place {
	repo := p.state.repo
	rel := path.Join(dir, name)
	if at, ok := p.places[rel]; ok {
		return at
	}
	full := filepath.Join(repo.top, filepath.FromSlash(rel))
	at := place{rel, imports.Tracked}
	info, err := os.Lstat(full)
	switch {
	case err != nil:
		at.git = imports.GitUnknown
	case info.Mode()&os.ModeSymlink != 0 && !repo.tracks(rel):
		at.git = imports.Untracked
	case info.Mode()&os.ModeSymlink != 0:
		link, err := os.Readlink(full)
		// Windows does not count a link to / as absolute.
		if err != nil || filepath.IsAbs(link) || strings.HasPrefix(filepath.ToSlash(link), "/") || links == 0 {
			at.git = imports.GitUnknown
		} else {
			at = p.follow(place{dir, imports.Tracked}, filepath.ToSlash(link), links-1)
		}
	case info.IsDir():
		submodule := repo.isSubmodule(rel)
		if _, err := os.Lstat(filepath.Join(full, ".git")); submodule || err == nil {
			at.git = imports.GitUnknown // another repository
		}
	}
	p.places[rel] = at
	return at
}

// relTo returns path relative to base with forward slashes, if it is inside.
func relTo(base, path string) (string, bool) {
	rel, err := filepath.Rel(base, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
