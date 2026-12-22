package project

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var gitTimeout = 10 * time.Second

// repoEnv lists the variables that point git at a particular repository or
// change how it reads a path argument. The editor may have been started from a
// git hook that set them for another repository.
var repoEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_COMMON_DIR",
	"GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_NAMESPACE", "GIT_PREFIX", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS",
	"GIT_ICASE_PATHSPECS",
}

// git runs one git command in dir and returns its standard output.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(repoEnv, name)
	}), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	// A killed git can leave a child holding the output pipe open.
	cmd.WaitDelay = time.Second
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// gitAdd stages the regular file at path in the repository containing dir.
func gitAdd(ctx context.Context, dir, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("git add: %s is not a regular file", path)
	}
	_, err = git(ctx, dir, "--literal-pathspecs", "add", "--", path)
	return err
}

// repo is what git said about the repository holding a workspace. tracked is
// nil when there is no repository or git could not read it.
type repo struct {
	dotGit string // nearest .git at or above the workspace, "" without one
	top    string // absolute path of the working tree, symlinks resolved
	index  string
	stamp  os.FileInfo // of index before it was listed, nil if it was missing
	racy   bool        // index was so new that a later write may keep its stamp

	// Paths relative to top, sorted. The submodules are in both lists.
	tracked, submodules []string
}

// tracks reports whether git tracks the file name.
func (r repo) tracks(name string) bool {
	_, found := slices.BinarySearch(r.tracked, name)
	return found
}

// isDir reports whether name is a directory that holds tracked files.
func (r repo) isDir(name string) bool {
	if name == "." {
		return true
	}
	name += "/"
	i, _ := slices.BinarySearch(r.tracked, name)
	return i < len(r.tracked) && strings.HasPrefix(r.tracked[i], name)
}

// readRepo reads the repository that holds dir. The names it keeps share the text
// of files, which are sorted and spelled with root in the place of dir.
func readRepo(ctx context.Context, dir, root string, files []string) repo {
	r := repo{dotGit: nearest(dir, ".git")}
	if r.dotGit == "" {
		return r
	}
	out, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-path", "index")
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	// Git before 2.31 echoes --path-format back as a third line.
	if err != nil || len(lines) != 2 {
		return r
	}
	r.top, r.index = filepath.FromSlash(lines[0]), filepath.FromSlash(lines[1])

	// Taken before listing, so an index written meanwhile looks changed later.
	r.stamp, _ = os.Stat(r.index)
	if r.stamp != nil {
		age := time.Since(r.stamp.ModTime())
		r.racy = age >= 0 && age < 100*time.Millisecond
	}
	out, err = git(ctx, r.top, "ls-files", "-z", "-s")
	if err != nil {
		return r
	}
	r.tracked = make([]string, 0, strings.Count(out, "\x00"))
	rel, _ := relTo(r.top, dir)
	above := strings.TrimSuffix(root, filepath.FromSlash(rel)) // the top, as root is spelled
	if rel == "." {
		above = root + string(filepath.Separator)
	}
	var others []string
	var places []int // of the others in tracked
	for record := range strings.SplitSeq(out, "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		if !ok || len(r.tracked) > 0 && r.tracked[len(r.tracked)-1] == name {
			continue // a file with a conflict has several records
		}
		for len(files) > 0 && strings.TrimPrefix(files[0], above) < name {
			files = files[1:]
		}
		if len(files) > 0 && strings.TrimPrefix(files[0], above) == name {
			name = strings.TrimPrefix(files[0], above)
		} else {
			others = append(others, name)
			places = append(places, len(r.tracked))
		}
		r.tracked = append(r.tracked, name)
		if strings.HasPrefix(meta, "160000 ") {
			r.submodules = append(r.submodules, strings.Clone(name))
		}
	}
	pack(others)
	for i, name := range others {
		r.tracked[places[i]] = name
	}
	return r
}

// changed reports whether reading the repository at dir again could give
// another answer.
func (r repo) changed(dir string) bool {
	if r.racy || nearest(dir, ".git") != r.dotGit {
		return true
	}
	if r.index == "" {
		return false
	}
	now, _ := os.Stat(r.index)
	if now == nil || r.stamp == nil {
		return (now == nil) != (r.stamp == nil)
	}
	return !os.SameFile(now, r.stamp) || now.Size() != r.stamp.Size() || !now.ModTime().Equal(r.stamp.ModTime())
}

// sameRepo reports whether r and other are readings of one repository.
func (r repo) sameRepo(other repo) bool {
	return r.dotGit == other.dotGit && r.top == other.top && r.index == other.index &&
		(r.tracked == nil) == (other.tracked == nil)
}

// pack moves texts into one string, so that they neither keep a longer one in
// memory nor lie scattered between garbage.
func pack(texts []string) {
	size := 0
	for _, text := range texts {
		size += len(text)
	}
	var all strings.Builder
	all.Grow(size)
	for i, text := range texts {
		all.WriteString(text)
		texts[i] = all.String()[all.Len()-len(text):]
	}
}
