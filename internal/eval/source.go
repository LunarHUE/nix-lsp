package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// source is where nix gets the flake from.
type source struct {
	top string // the git root, or the flake's directory outside git
	dir string // the flake's directory below top, "" for top
	git bool
}

const gitTimeout = 10 * time.Second

// git runs a git command that only reads.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(repoEnv, name)
	}), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

func findSource(ctx context.Context, root string) source {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	out, err := git(ctx, root, "rev-parse", "--show-toplevel")
	top := strings.TrimSuffix(out, "\n")
	if err != nil || top == "" {
		return source{top: root}
	}
	rel, err := filepath.Rel(top, root)
	if err != nil || !filepath.IsLocal(rel) {
		return source{top: root}
	}
	if rel == "." {
		rel = ""
	}
	return source{top: top, dir: rel, git: true}
}

// ref is the flake reference, at a git revision unless rev is "". Encoding the
// path as a URL keeps "?", "#" and "^" in it from having a meaning.
func (s source) ref(rev string) string {
	if !s.git {
		return "path:" + (&url.URL{Path: s.top}).EscapedPath()
	}
	ref := "git+file://" + (&url.URL{Path: s.top}).EscapedPath()
	var query []string
	if s.dir != "" {
		query = append(query, "dir="+strings.ReplaceAll(url.QueryEscape(filepath.ToSlash(s.dir)), "+", "%20"))
	}
	if rev != "" {
		// A shallow clone has the revision but not its history.
		query = append(query, "rev="+rev, "shallow=1")
	}
	if len(query) > 0 {
		ref += "?" + strings.Join(query, "&")
	}
	return ref
}

// storePath asks nix where it copied the flake to, which is how it names the
// files in values and errors.
func storePath(ctx context.Context, nix, dataDir, ref string, src source) (string, error) {
	args := append([]string{"flake", "metadata", "--json"}, safeFlags...)
	cmd := exec.Command(nix, append(args, ref)...)
	cmd.Dir = "/"
	cmd.Env = nixEnv(dataDir)
	cmd.WaitDelay = killWait
	isolate(cmd)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	restrain(cmd.Process.Pid, 0)
	stop := context.AfterFunc(ctx, func() { killGroup(cmd) })
	err := cmd.Wait()
	stop()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", ErrTimeout
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", parseError(stderr.String(), files{root: src.top})
	}
	var metadata struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(stdout.String()), &metadata); err != nil {
		return "", fmt.Errorf("read nix flake metadata: %w", err)
	}
	return metadata.Path, nil
}

// Head returns the commit that is checked out, and whether tracked files differ
// from it. rev is "" outside git and before the first commit.
func (e *Engine) Head(ctx context.Context) (rev string, dirty bool) {
	src := findSource(ctx, e.cfg.Root)
	if !src.git {
		return "", false
	}
	out, err := git(ctx, src.top, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", false
	}
	changed, err := git(ctx, src.top, "diff-index", "--name-only", "-z", "HEAD", "--")
	return strings.TrimSpace(out), err != nil || changed != ""
}

// stateKey names the present content of the files nix would read: the commit, and
// every tracked file that differs from it. Outside git it is every file's size and
// time.
func stateKey(ctx context.Context, root string) string {
	src := findSource(ctx, root)
	h := sha256.New()
	fmt.Fprintf(h, "%q %q\n", src.top, src.dir)
	if !src.git {
		seen := 0
		_ = filepath.WalkDir(src.top, func(path string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			if seen++; seen > 50_000 {
				return filepath.SkipAll
			}
			if info, err := d.Info(); err == nil && !d.IsDir() {
				fmt.Fprintf(h, "%q %d %d\n", path, info.Size(), info.ModTime().UnixNano())
			}
			return nil
		})
		return hex.EncodeToString(h.Sum(nil))
	}
	head, err := git(ctx, src.top, "rev-parse", "--verify", "HEAD^{commit}")
	list := []string{"diff-index", "--name-only", "-z", "HEAD", "--"}
	if err != nil {
		list = []string{"ls-files", "-z"}
	}
	fmt.Fprintf(h, "%s\n", head)
	changed, _ := git(ctx, src.top, list...)
	for _, name := range strings.Split(changed, "\x00") {
		if name != "" {
			hashFile(h, src.top, name)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// hashFile adds a file's name and content. A very large file counts by size and
// time.
func hashFile(h hash.Hash, top, name string) {
	path := filepath.Join(top, name)
	info, err := os.Lstat(path)
	if err != nil {
		fmt.Fprintf(h, "%q is gone\n", name)
		return
	}
	fmt.Fprintf(h, "%q %d %v\n", name, info.Size(), info.Mode())
	if !info.Mode().IsRegular() || info.Size() > 8<<20 {
		fmt.Fprintf(h, "%d\n", info.ModTime().UnixNano())
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = io.Copy(h, f)
}

// moduleWords are what a file needs to add an option or a module. The list of
// options stays when no such file changes.
var moduleWords = []string{"options", "mkOption", "mkEnableOption", "imports", "modules", "inputs"}

func optionsKey(ctx context.Context, root string, host Host) string {
	src := findSource(ctx, root)
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q %q\n", src.top, src.dir, host.Kind, host.Name)
	hashFile(h, src.top, filepath.Join(src.dir, "flake.lock"))
	var names []string
	if src.git {
		out, _ := git(ctx, src.top, "ls-files", "-z", "--", "*.nix")
		names = strings.Split(out, "\x00")
	} else {
		_ = filepath.WalkDir(src.top, func(path string, d fs.DirEntry, err error) error {
			if err == nil && filepath.Ext(path) == ".nix" && len(names) < 50_000 {
				if rel, err := filepath.Rel(src.top, path); err == nil {
					names = append(names, rel)
				}
			}
			return nil
		})
	}
	for _, name := range names {
		path := filepath.Join(src.top, name)
		if info, err := os.Stat(path); name == "" || err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			continue
		}
		text, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(moduleWords, func(word string) bool { return strings.Contains(string(text), word) }) {
			fmt.Fprintf(h, "%q %x\n", name, sha256.Sum256(text))
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
