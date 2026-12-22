package format

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
)

// program writes an executable shell script and returns its path.
func program(t *testing.T, dir, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not run scripts by their first line")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!"+sh+"\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFind(t *testing.T) {
	base := t.TempDir()
	repo, one, two := filepath.Join(base, "repo"), filepath.Join(base, "one"), filepath.Join(base, "two")
	inRepo := program(t, filepath.Join(repo, "bin"), "nixfmt", "")
	program(t, filepath.Join(repo, "bin"), "own", "")
	alejandra := program(t, one, "alejandra", "")
	nixfmt := program(t, two, "nixfmt", "")
	if err := os.WriteFile(filepath.Join(one, "plain"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	links := filepath.Join(base, "links")
	if err := os.Mkdir(links, 0o755); err != nil {
		t.Fatal(err)
	}
	// A link outside the folder to a program inside it, and the other way round.
	for from, to := range map[string]string{
		filepath.Join(links, "nixfmt"):       inRepo,
		filepath.Join(repo, "bin", "linked"): nixfmt,
	} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	linkedRepo := filepath.Join(base, "linked-repo")
	if err := os.Symlink(repo, linkedRepo); err != nil {
		t.Fatal(err)
	}
	path := func(dirs ...string) string { return strings.Join(dirs, string(os.PathListSeparator)) }

	for _, test := range []struct {
		name    string
		setting []string
		path    string
		root    string
		want    string // the program and its arguments, or part of the error
	}{
		{"nixfmt comes first", nil, path(one, two), repo, nixfmt},
		{"the one there is", nil, path(one), repo, alejandra},
		{"none", nil, path(base), repo, "Install nixfmt, alejandra or nixpkgs-fmt"},
		{"no PATH", nil, "", repo, "Install nixfmt"},
		{"a program of the folder is skipped", nil, path(filepath.Join(repo, "bin"), one, two), repo, nixfmt},
		{"only a program of the folder", nil, path(filepath.Join(repo, "bin")), repo, "Install nixfmt"},
		{"through a link out of the folder", nil, path(links, one), repo, alejandra},
		{"through a link to the folder", nil, path(filepath.Join(linkedRepo, "bin"), one), repo, alejandra},
		{"the folder is opened through a link", nil, path(filepath.Join(repo, "bin"), one), linkedRepo, alejandra},
		{"relative entries of PATH", nil, path("", ".", "repo/bin", one), repo, alejandra},
		{"setting with a name", []string{"alejandra", "-q"}, path(one, two), repo, alejandra + " -q"},
		{"setting with a path", []string{alejandra, "-q"}, "", repo, alejandra + " -q"},
		{"setting not found", []string{"absent"}, path(one), repo, "'absent' was not found"},
		{"setting not found at a path", []string{filepath.Join(one, "absent")}, path(one), repo, "was not found"},
		{"setting names a plain file", []string{"plain"}, path(one), repo, "'plain' was not found"},
		{"setting names a directory", []string{one}, path(one), repo, "was not found"},
		{"setting with a relative path", []string{"./bin/own"}, path(one), repo, "must be a name or an absolute path"},
		{"setting in the folder", []string{filepath.Join(repo, "bin", "own")}, path(one), repo, "inside the opened folder"},
		{"setting found only in the folder", []string{"own"}, path(filepath.Join(repo, "bin")), repo, "inside the opened folder"},
		{"setting links out of the folder", []string{filepath.Join(repo, "bin", "linked")}, "", repo, "inside the opened folder"},
		{"no folder", nil, path(one, two), "", nixfmt},
	} {
		t.Run(test.name, func(t *testing.T) {
			var roots []string
			if test.root != "" {
				roots = []string{test.root}
			}
			got, err := Find(test.setting, test.path, roots)
			if err != nil {
				if got != nil || !strings.Contains(err.Error(), test.want) {
					t.Errorf("got %q and error %q, want %q", got, err, test.want)
				}
			} else if strings.Join(got, " ") != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("x", 100)
	for _, test := range []struct {
		name, body, source, want, err string
	}{
		{name: "formats", body: "echo \"in $PWD\"; cat", source: "1\n", want: "in /\n1\n"},
		{name: "ignores warnings", body: "echo careful >&2; cat", source: "1\n", want: "1\n"},
		{name: "does not read", body: "echo 2", source: strings.Repeat("1", 1<<20), want: "2\n"},
		{name: "empty file", body: "cat", source: ""},
		{name: "no output", body: "true", source: "1\n", err: "fmt printed nothing"},
		{name: "fails", body: "echo; echo 'Warning: old' >&2; echo 'a.nix:1:3:' >&2; echo '  |' >&2; echo '1 | {' >&2; printf '\\033[31mno  end\\033[0m\\n' >&2; exit 1",
			source: "{\n", err: "fmt failed: a.nix:1:3: no end"},
		{name: "fails silently", body: "exit 3", source: "{\n", err: "fmt failed: exit status 3"},
		{name: "long error", body: "echo " + strings.Repeat(big, 10) + " >&2; exit 1", source: "1", err: "fmt failed: " + big + big + "..."},
		{name: "output without end", body: "while :; do echo " + strings.Repeat(big, 10) + "; done", source: "1", err: "fmt printed far more than the file holds"},
		{name: "not text", body: "printf '\\377'", source: "1", err: "fmt printed something that is not UTF-8 text"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := program(t, filepath.Join(dir, strings.ReplaceAll(test.name, " ", "-")), "fmt", test.body)
			got, err := Run(context.Background(), []string{path}, []byte(test.source))
			message := ""
			if err != nil {
				message = err.Error()
			}
			if string(got) != test.want || message != test.err {
				t.Errorf("got %q and error %q, want %q and %q", got, message, test.want, test.err)
			}
		})
	}
}

func TestRunStops(t *testing.T) {
	old := timeout
	defer func() { timeout = old }()
	// The child of the shell keeps the output open.
	path := program(t, t.TempDir(), "fmt", "sleep 60")

	timeout = 50 * time.Millisecond
	start := time.Now()
	if _, err := Run(context.Background(), []string{path}, []byte("1")); err == nil || !strings.Contains(err.Error(), "took longer than") {
		t.Errorf("error = %v, want one about the time", err)
	}
	timeout = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Run(ctx, []string{path}, []byte("1")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the one of the context", err)
	}
	if spent := time.Since(start); spent > 30*time.Second {
		t.Errorf("stopping took %v", spent)
	}
}

func TestEdits(t *testing.T) {
	for _, test := range []struct {
		name, old, new string
		want           []edit.Edit
	}{
		{"same", "{ }\n", "{ }\n", nil},
		{"indentation", "{\na = 1;\n}\n", "{\n  a = 1;\n}\n", []edit.Edit{{Start: 2, End: 2, Text: "  "}}},
		{"less indentation", "{\n    a = 1;\n}\n", "{\n  a = 1;\n}\n", []edit.Edit{{Start: 4, End: 6}}},
		{"two places", "{a=1;}", "{ a = 1; }", []edit.Edit{{Start: 1, End: 1, Text: " "}, {Start: 2, End: 2, Text: " "}, {Start: 3, End: 3, Text: " "}, {Start: 5, End: 5, Text: " "}}},
		{"parentheses go", "a = (b);", "a = b;", []edit.Edit{{Start: 4, End: 5}, {Start: 6, End: 7}}},
		{"last line", "1", "1\n", []edit.Edit{{Start: 1, End: 1, Text: "\n"}}},
		{"only blanks", " \n ", "", []edit.Edit{{Start: 0, End: 3}}},
		{"line ends", "a\r\nb\r\n", "a\nb\n", []edit.Edit{{Start: 1, End: 3, Text: "\n"}, {Start: 4, End: 6, Text: "\n"}}},
		{"comment", "/* é */\n1", "# é\n1", []edit.Edit{{Start: 0, End: 8, Text: "# é"}}},
		{"another text", "abc", "xyz", []edit.Edit{{Start: 0, End: 3, Text: "xyz"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Edits([]byte(test.old), []byte(test.new))
			result, ok := edit.Apply([]byte(test.old), got)
			if !ok || string(result) != test.new {
				t.Fatalf("%v gives %q, want %q", got, result, test.new)
			}
			same := len(got) == len(test.want)
			for i := 0; same && i < len(got); i++ {
				same = got[i] == test.want[i]
			}
			if !same {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// TestEditsAlwaysGiveTheOutput checks the result on random changes, most of them
// ones that no formatter makes.
func TestEditsAlwaysGiveTheOutput(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	pieces := []string{" ", "\n", "\r\n", "\t", "a", "é", "(", ")", ";", "𝒳", "\xff", "ab ab ab", "{ x = 1; }\n"}
	text := func(n int) []byte {
		var b bytes.Buffer
		for range n {
			b.WriteString(pieces[random.Intn(len(pieces))])
		}
		return b.Bytes()
	}
	for range 3000 {
		old := text(random.Intn(60))
		changed := bytes.Clone(old)
		for range random.Intn(4) {
			at := random.Intn(len(changed) + 1)
			end := min(len(changed), at+random.Intn(5))
			changed = append(append(bytes.Clone(changed[:at]), text(random.Intn(3))...), changed[end:]...)
		}
		edits := Edits(old, changed)
		got, ok := edit.Apply(old, edits)
		if !ok || !bytes.Equal(got, changed) {
			t.Fatalf("%q to %q: %v gives %q", old, changed, edits, got)
		}
	}
}
