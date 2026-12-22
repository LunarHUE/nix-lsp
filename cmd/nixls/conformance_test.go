package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

var binary string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "nixls-conformance")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		binary = filepath.Join(dir, "nixls.exe") // Windows runs nothing without the ending
		if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build nixls: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}())
}

func frame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

func request(id, method string) string {
	return frame(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":%q}`, id, method))
}

func notification(method string) string {
	return frame(fmt.Sprintf(`{"jsonrpc":"2.0","method":%q}`, method))
}

// initialize turns the dataset loads off, so the server never uses the network.
func initialize(id, rootURI string) string {
	return frame(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"initialize","params":{"rootUri":%q,`+
		`"initializationOptions":{"optionsPath":"off","packagesPath":"off"}}}`, id, rootURI))
}

// process is one running nixls.
type process struct {
	ctx    context.Context
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *lsp.Reader
}

// start runs the binary for at most limit. Killing the process closes its pipes,
// so the limit also bounds every read. A failed test logs what it wrote to stderr.
func start(t *testing.T, limit time.Duration) *process {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	cmd := exec.CommandContext(ctx, binary)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("stderr:\n%s", &stderr)
		}
	})
	return &process{ctx: ctx, cmd: cmd, stdin: stdin, stdout: lsp.NewReader(stdout)}
}

// wait returns the exit code. Read the output to its end first.
func (p *process) wait(t *testing.T) int {
	t.Helper()
	_ = p.cmd.Wait()
	if p.ctx.Err() != nil {
		t.Errorf("server did not exit in time")
	}
	return p.cmd.ProcessState.ExitCode()
}

func TestConformance(t *testing.T) {
	// A broken file makes the server publish diagnostics as soon as it can.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "broken.nix"), []byte("{ a = ; }"), 0o644); err != nil {
		t.Fatal(err)
	}

	init := initialize("0", "")
	shutdown := request("9", "shutdown")
	exit := notification("exit")

	// The last frame is sent once every reply has arrived, and then the input is
	// closed, so an exit cannot cancel a request the case is about. A reply is
	// written as "id result" or "id error-code".
	cases := []struct {
		name        string
		frames      []string
		wantReplies []string
		wantExit    int
	}{
		{"clean session", []string{init, notification("initialized"), shutdown, exit}, []string{"0 ok", "9 null"}, 0},
		{"workspace diagnostics follow initialize", []string{initialize("0", fileURI(t, root)), shutdown, exit}, []string{"0 ok", "9 null"}, 0},
		{"exit without shutdown", []string{init, exit}, []string{"0 ok"}, 1},
		{"exit before initialize", []string{exit}, nil, 1},
		{"input ends between frames", []string{init, ""}, []string{"0 ok"}, 0},
		{"empty input", []string{""}, nil, 0},
		{"request before initialize", []string{request("1", "textDocument/hover"), init, shutdown, exit}, []string{"1 -32002", "0 ok", "9 null"}, 0},
		{"notification before initialize", []string{notification("textDocument/didOpen"), init, shutdown, exit}, []string{"0 ok", "9 null"}, 0},
		{"second initialize", []string{init, initialize("1", ""), shutdown, exit}, []string{"0 ok", "1 -32600", "9 null"}, 0},
		{"request after shutdown", []string{init, shutdown, request("1", "textDocument/hover"), exit}, []string{"0 ok", "9 null", "1 -32600"}, 0},
		{"unknown method", []string{init, request("1", "custom/unknown"), ""}, []string{"0 ok", "1 -32601"}, 0},
		{"unknown notification", []string{init, notification("$/unknown"), shutdown, exit}, []string{"0 ok", "9 null"}, 0},
		{"body is not JSON", []string{init, frame(`{"id":`), shutdown, exit}, []string{"0 ok", "null -32700", "9 null"}, 0},
		{"empty body", []string{init, frame(""), shutdown, exit}, []string{"0 ok", "null -32700", "9 null"}, 0},
		{"batch array", []string{init, frame(`[]`), shutdown, exit}, []string{"0 ok", "null -32600", "9 null"}, 0},
		{"wrong method type", []string{init, frame(`{"jsonrpc":"2.0","id":"a","method":1}`), shutdown, exit}, []string{"0 ok", `"a" -32600`, "9 null"}, 0},
		{"wrong id type", []string{init, frame(`{"jsonrpc":"2.0","id":{},"method":"x"}`), shutdown, exit}, []string{"0 ok", "null -32600", "9 null"}, 0},
		{"unusable response", []string{init, frame(`{"jsonrpc":"2.0","id":{},"result":1}`), shutdown, exit}, []string{"0 ok", "9 null"}, 0},
		{"truncated header", []string{init, "Content-Length: 10\r\n"}, []string{"0 ok"}, 1},
		{"truncated body", []string{init, "Content-Length: 10\r\n\r\n{"}, []string{"0 ok"}, 1},
		{"oversize length", []string{init, "Content-Length: 67108865\r\n\r\n"}, []string{"0 ok"}, 1},
		{"overflowing length", []string{init, "Content-Length: 99999999999999999999\r\n\r\n"}, []string{"0 ok"}, 1},
		{"negative length", []string{init, "Content-Length: -1\r\n\r\n"}, []string{"0 ok"}, 1},
		{"oversize header", []string{init, "X-Pad: " + strings.Repeat("a", 9000) + "\r\n"}, []string{"0 ok"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := start(t, 10*time.Second)
			reader := server.stdout
			last := len(tc.frames) - 1
			io.WriteString(server.stdin, strings.Join(tc.frames[:last], ""))
			var got []string
			for len(got) < len(tc.wantReplies) {
				reply, err := readReply(reader, len(got) > 0)
				if err != nil {
					t.Errorf("read reply: %v", err)
					break
				}
				got = append(got, reply)
			}
			// The server may already have exited, so a write error is not a failure.
			io.WriteString(server.stdin, tc.frames[last])
			server.stdin.Close()
			for {
				reply, err := readReply(reader, true)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("after the last frame: %v", err)
					break
				}
				got = append(got, reply)
			}
			code := server.wait(t)

			if !slices.Equal(got, tc.wantReplies) {
				t.Errorf("replies = %q, want %q", got, tc.wantReplies)
			}
			if code != tc.wantExit {
				t.Errorf("exit code = %d, want %d", code, tc.wantExit)
			}
		})
	}
}

// readReply returns the next response, skipping server notifications. Those are
// an error until the first reply, which must be the server's first message.
func readReply(reader *lsp.Reader, allowNotifications bool) (string, error) {
	for {
		body, err := reader.ReadFrame()
		if err != nil {
			return "", err
		}
		var msg struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Error  *lsp.ResponseError
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			return "", err
		}
		switch {
		case msg.Method != "" && allowNotifications:
			continue
		case msg.Method != "":
			return "", fmt.Errorf("%s sent before the first reply", msg.Method)
		case msg.Error != nil:
			return fmt.Sprintf("%s %d", msg.ID, msg.Error.Code), nil
		case string(msg.Result) == "null":
			return string(msg.ID) + " null", nil
		default:
			return string(msg.ID) + " ok", nil
		}
	}
}
