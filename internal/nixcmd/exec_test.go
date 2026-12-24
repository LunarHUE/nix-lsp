package nixcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// script puts a shell script named nix on an otherwise empty PATH.
func script(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not run scripts by their first line")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nix"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestExec(t *testing.T) {
	script(t, `printf '%s|' "$PWD" "$EXTRA" "$@"; read -r line && echo "read $line"; echo noise >&2`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec{}.Run(t.Context(), Command{Name: "nix", Args: []string{"a b", "$HOME", ";ls"}, Dir: dir, Env: []string{"EXTRA=x"}})
	if want := dir + "|x|a b|$HOME|;ls|"; err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

func TestExecLinter(t *testing.T) {
	script(t, `read -r line; echo "$line"; exit "$line"`)
	for status, ok := range map[string]bool{"0": true, "1": true, "2": false} {
		out, err := Exec{}.Run(t.Context(), Command{Name: "nix", Dir: "/", Stdin: status + "\n", Found: 1})
		if (err == nil) != ok || ok && out != status+"\n" {
			t.Errorf("status %s: got %q, %v", status, out, err)
		}
	}
	if _, err := (Exec{}).Run(t.Context(), Command{Name: "nix", Dir: "/", Stdin: "1\n"}); err == nil {
		t.Error("status 1 is a success without Found")
	}
}

func TestExecErrors(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"error line", `echo "warning: x" >&2; printf '\033[31;1merror:\033[0m no such host\n' >&2; exit 1`, "no such host"},
		{"last one", `printf 'error:\n   … while fetching\n\n   error: HTTP error 404\n\n   response body\n' >&2; exit 1`, "HTTP error 404"},
		{"on the next line", `printf 'error:\n\n   it broke\n' >&2; exit 1`, "it broke"},
		{"no error line", `echo "command not understood" >&2; exit 1`, "command not understood"},
		{"silent", `exit 3`, "nix failed: exit status 3"},
		{"control characters", `printf 'error: a\007b\n' >&2; exit 1`, "ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script(t, tc.body)
			_, err := Exec{}.Run(t.Context(), Command{Name: "nix", Dir: "/"})
			if err == nil || err.Error() != tc.want {
				t.Errorf("got %v, want %s", err, tc.want)
			}
		})
	}
	t.Run("long", func(t *testing.T) {
		script(t, `i=0; while [ $i -lt 2000 ]; do printf 'error: %0500d' 1 >&2; i=$((i+1)); done; exit 1`)
		_, err := Exec{}.Run(t.Context(), Command{Name: "nix", Dir: "/"})
		if err == nil || len(err.Error()) > maxMessage+3 {
			t.Errorf("got %v", err)
		}
	})
	t.Run("too much output", func(t *testing.T) {
		script(t, `while :; do echo 0123456789012345678901234567890123456789; done`)
		if _, err := (Exec{}).Run(t.Context(), Command{Name: "nix", Dir: "/"}); err == nil {
			t.Error("no error")
		}
	})
}

func TestExecCancel(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	script(t, `: > "$STARTED"; while :; do :; done`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	begin := time.Now()
	_, err := Exec{}.Run(ctx, Command{Name: "nix", Dir: "/", Env: []string{"STARTED=" + started}})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if took := time.Since(begin); took > 10*time.Second {
		t.Errorf("took %v", took)
	}
}
