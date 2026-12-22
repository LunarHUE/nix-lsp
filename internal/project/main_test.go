package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestMain gives every git process in this package, including the ones the
// code under test starts, a fixed identity and no user or system config.
func TestMain(m *testing.M) {
	for _, name := range repoEnv {
		os.Unsetenv(name)
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "test",
		"GIT_AUTHOR_EMAIL":    "test@example.invalid",
		"GIT_COMMITTER_NAME":  "test",
		"GIT_COMMITTER_EMAIL": "test@example.invalid",
	} {
		os.Setenv(name, value)
	}
	os.Exit(m.Run())
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

func needNonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() <= 0 { // -1 on Windows, where chmod does not lock a directory
		t.Skip("chmod does not restrict this user")
	}
}

// tree writes files given as path, content pairs and returns the real path of
// root, so expectations hold where the temp directory is itself a symlink.
func tree(t *testing.T, root string, pathContent ...string) string {
	t.Helper()
	for i := 0; i < len(pathContent); i += 2 {
		writeFile(t, filepath.Join(root, filepath.FromSlash(pathContent[i])), pathContent[i+1])
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
}

// fakeGit puts a shell script named git first in PATH. "$GIT" in the script is
// the real git.
func fakeGit(t *testing.T, script string) {
	t.Helper()
	needGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not run scripts by their first line")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	dir := t.TempDir()
	body := "#!" + shell + "\nGIT=" + real + "\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func stagedFiles(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(out)), " ")
}
