package eval

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
)

// TestMeasure times every question about a real flake. Run it with
//
//	NIXLS_MEASURE=/path/to/flake NIXLS_MEASURE_OPTIONS="a.b c.d" go test -run TestMeasure -v ./internal/eval
func TestMeasure(t *testing.T) {
	root := os.Getenv("NIXLS_MEASURE")
	if root == "" {
		t.Skip("NIXLS_MEASURE is not set")
	}
	nix, err := exec.LookPath("nix")
	if err != nil {
		t.Fatal(err)
	}
	e := New(Config{Nix: nix, Root: root, DataDir: t.TempDir(), Memory: 4 << 30, Timeout: 3 * time.Minute, Idle: time.Minute})
	defer e.Close()
	step := func(name string, work func() error) {
		started := time.Now()
		err := work()
		_ = e.lane.acquire(t.Context(), priorityAsk)
		var now int64
		if e.sess != nil {
			e.note(e.sess)
			now = residentBytes(e.sess.cmd.Process.Pid)
		}
		t.Logf("%-40s %6d ms, %4d MB now, %4d MB peak", name, time.Since(started).Milliseconds(), now>>20, max(e.peak, now)>>20)
		e.lane.release()
		var failure *Error
		if errors.As(err, &failure) {
			t.Logf("  %s\n  %s:%d:%d %v", failure.Message, failure.File, failure.Line, failure.Column, failure.Option)
			if os.Getenv("NIXLS_MEASURE_TRACE") != "" {
				t.Log(failure.Trace)
			}
		} else if err != nil {
			t.Logf("  %v", err)
		}
	}
	var hosts []Host
	step("hosts", func() (err error) { hosts, err = e.Hosts(t.Context()); return })
	for _, host := range hosts {
		t.Log(host)
		for _, name := range strings.Fields(os.Getenv("NIXLS_MEASURE_OPTIONS")) {
			for _, turn := range []string{"", " again"} {
				step(name+turn, func() error {
					path, file, _ := strings.Cut(name, "@")
					if file != "" {
						file = root + "/" + file
					}
					o, err := e.Option(t.Context(), host, strings.Split(path, "."), file)
					if turn == "" && o != nil {
						t.Logf("  %+v", *o)
					}
					return err
				})
			}
		}
		step("packages", func() error {
			p, err := e.Packages(t.Context(), host, "")
			t.Logf("  %d packages", len(p))
			return err
		})
		step("check", func() error { return e.Check(t.Context(), host) })
		step("option list", func() error {
			r, err := e.OptionList(t.Context(), host)
			if err != nil {
				return err
			}
			defer r.Close()
			ix, err := options.Parse(r)
			if err != nil {
				return err
			}
			t.Logf("  %d options, %d MB", ix.Len(), len(ix.Bytes())>>20)
			return nil
		})
	}
}
