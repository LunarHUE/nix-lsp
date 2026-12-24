package nixcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	maxStdout = 1 << 20
	// keptStderr is the end of stderr, where Nix puts the cause.
	keptStderr = 64 << 10
	maxMessage = 300
)

// Exec runs commands for real. A cancelled one is interrupted, and killed when it
// has not stopped after a few seconds.
type Exec struct{}

// Run implements Runner. Its error is one line to show the user.
func (Exec) Run(ctx context.Context, c Command) (string, error) {
	program := c.Name
	if program == "nix" {
		var err error
		if program, err = Find(); err != nil {
			return "", err
		}
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	stdout := &head{limit: maxStdout, full: stop}
	stderr := &tail{limit: keptStderr}
	cmd := exec.CommandContext(ctx, program, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	if c.Stdin != "" {
		cmd.Stdin = strings.NewReader(c.Stdin)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case stdout.over:
		return "", fmt.Errorf("%s printed too much", c.Name)
	case err != nil && ctx.Err() != nil:
		return "", ctx.Err()
	case c.Found != 0 && errors.As(err, &exit) && exit.ExitCode() == c.Found:
		// The output has what it found.
	case errors.Is(err, exec.ErrNotFound):
		return "", fmt.Errorf("%s is not on the PATH of the language server", c.Name)
	case err != nil:
		if message := lastError(string(stderr.kept)); message != "" {
			return "", errors.New(message)
		}
		return "", fmt.Errorf("%s failed: %w", c.Name, err)
	}
	return string(stdout.kept), nil
}

var escapeCodes = regexp.MustCompile("\x1b\\[[0-9;]*[A-Za-z]")

// lastError returns the last "error:" in what Nix printed, which is the cause,
// or else the last line.
func lastError(stderr string) string {
	stderr = escapeCodes.ReplaceAllString(stderr, "")
	if i := strings.LastIndex(stderr, "error:"); i >= 0 {
		stderr = strings.TrimSpace(stderr[i+len("error:"):])
		stderr, _, _ = strings.Cut(stderr, "\n")
	}
	stderr = strings.TrimSpace(stderr)
	line := stderr[strings.LastIndexByte(stderr, '\n')+1:]
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(line, ""))
	if len(line) > maxMessage {
		line = strings.ToValidUTF8(line[:maxMessage], "") + "..."
	}
	return line
}

// head keeps the start of a stream and stops the program when it is full.
type head struct {
	kept  []byte
	limit int
	over  bool
	full  func()
}

func (h *head) Write(p []byte) (int, error) {
	if len(h.kept)+len(p) > h.limit {
		h.over = true
		h.full()
		return len(p), nil
	}
	h.kept = append(h.kept, p...)
	return len(p), nil
}

// tail keeps the end of a stream.
type tail struct {
	kept  []byte
	limit int
}

func (t *tail) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p...)
	if over := len(t.kept) - t.limit; over > t.limit {
		t.kept = append([]byte(nil), t.kept[over:]...)
	}
	return len(p), nil
}
