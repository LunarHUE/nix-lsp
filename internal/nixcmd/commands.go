package nixcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// noPrompt keeps git from waiting for a password nobody can type.
const noPrompt = "GIT_TERMINAL_PROMPT=0"

// UpdateInput updates one input of the flake in dir. byName says that `nix flake
// update` takes input names, see dialect.Dialect.UpdatesByName.
func UpdateInput(dir, name string, byName bool) (Command, error) {
	if !syntax.IsPlainAttr(name) {
		return Command{}, fmt.Errorf("%q is not a plain input name", name)
	}
	if byName {
		return flakeInDir(dir, "update", "--no-accept-flake-config", "--", name)
	}
	return flakeInDir(dir, "lock", "--no-accept-flake-config", "--update-input", name)
}

// UpdateInputs updates every input of the flake in dir.
func UpdateInputs(dir string) (Command, error) {
	return flakeInDir(dir, "update", "--no-accept-flake-config")
}

func flakeInDir(dir string, args ...string) (Command, error) {
	if !filepath.IsAbs(dir) {
		return Command{}, fmt.Errorf("%q is not an absolute path", dir)
	}
	return Command{Name: "nix", Args: flakeArgs(args...), Dir: dir, Env: []string{noPrompt}}, nil
}

func flakeArgs(args ...string) []string {
	return append([]string{
		"--extra-experimental-features", "nix-command", "--extra-experimental-features", "flakes", "flake",
	}, args...)
}

// Prefetch downloads what f does and prints its hash. It runs in /, so no file
// of the workspace can take part.
func Prefetch(f fetchers.Fetch) (Command, error) {
	if !f.Safe() {
		return Command{}, fmt.Errorf("%q is not an address to download from", f.URL)
	}
	if f.Method == fetchers.Git {
		query := "?ref=" + f.Ref
		if !strings.HasPrefix(f.Ref, "refs/") {
			query = "?rev=" + f.Ref
		}
		return Command{
			Name: "nix",
			Args: flakeArgs("prefetch", "--json", "--", "git+"+f.URL+query+"&shallow=1"),
			Dir:  "/",
			Env:  []string{noPrompt, "GIT_ALLOW_PROTOCOL=http:https"},
		}, nil
	}
	// The name is set because one taken from the address may not be allowed in the
	// store.
	args := []string{"--print-path", "--name", "source", "--type", string(f.Hash.Algo)}
	if f.Method == fetchers.Unpack {
		args = append(args, "--unpack")
	}
	return Command{Name: "nix-prefetch-url", Args: append(args, "--", f.URL), Dir: "/"}, nil
}

// ShellCheck checks a bash script and prints the errors and warnings as JSON. program
// is its absolute path. --norc and the empty variable keep it from reading options
// that a project or the environment sets, and without -x it reads no other file.
func ShellCheck(program, script string) Command {
	return Command{
		Name:  program,
		Args:  []string{"--norc", "-f", "json1", "-s", "bash", "-S", "warning", "-"},
		Dir:   "/",
		Env:   []string{"SHELLCHECK_OPTS="},
		Stdin: script,
		Found: 1,
	}
}

// Hash downloads what f does and returns the hash the fetcher expects. It
// refuses the results where Nix and the fetcher in nixpkgs do not agree.
func Hash(ctx context.Context, r Runner, f fetchers.Fetch) ([]byte, error) {
	c, err := Prefetch(f)
	if err != nil {
		return nil, err
	}
	out, err := r.Run(ctx, c)
	if err != nil {
		return nil, err
	}
	hash, path, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if f.Method == fetchers.Git {
		var result struct{ Hash, StorePath string }
		if json.Unmarshal([]byte(out), &result) == nil {
			hash, path = result.Hash, result.StorePath
		}
	}
	digest, ok := fetchers.ParseDigest(f.Hash.Algo, strings.TrimSpace(hash))
	path = strings.TrimSpace(path)
	if !ok || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%s did not print a hash", c.Name)
	}
	switch f.Method {
	case fetchers.Unpack:
		// fetchzip puts a lone file in a directory first, and hashes that.
		if info, err := os.Stat(path); err != nil {
			return nil, err
		} else if !info.IsDir() {
			return nil, errors.New("the archive holds a single file, which fetchers hash differently")
		}
	case fetchers.Git:
		return digest, checkGit(path, f.Submodules)
	}
	return digest, nil
}

// checkGit refuses a checkout that git itself would have written differently.
func checkGit(path string, submodules bool) error {
	if _, err := os.Lstat(filepath.Join(path, ".gitmodules")); err == nil && submodules {
		return errors.New("the repository has submodules, which this hash would leave out")
	}
	info, err := os.Lstat(filepath.Join(path, ".gitattributes"))
	if err != nil {
		return nil
	}
	const limit = 1 << 20
	var attributes []byte
	if info.Mode().IsRegular() && info.Size() <= limit {
		attributes, err = os.ReadFile(filepath.Join(path, ".gitattributes"))
	}
	text := string(attributes)
	if err != nil || attributes == nil && info.Size() > 0 ||
		strings.Contains(text, "eol=crlf") || strings.Contains(text, "ident") || strings.Contains(text, "working-tree-encoding") {
		return errors.New("the repository changes files on checkout in .gitattributes, so the hash is not certain")
	}
	return nil
}
