package growth

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// claimsEnv names a directory in which the workers of one test share its cases.
const claimsEnv = "NIXLS_GROWTH_CLAIMS"

// maxWorkers bounds the counting processes that run at a time. There is one step
// counter in a process, so only processes can count side by side. Each of them
// holds a server and its tables, so more would cost memory.
var maxWorkers = min(4, runtime.GOMAXPROCS(0))

// slots is shared by all tests, so that together they stay below maxWorkers.
var slots = make(chan struct{}, maxWorkers)

// buildDir holds the instrumented test binary. Every test runs the same one.
var buildDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if buildDir != "" {
		os.RemoveAll(buildDir)
	}
	os.Exit(code)
}

var countingBinary = sync.OnceValues(func() (string, error) {
	var err error
	if buildDir, err = os.MkdirTemp("", "nixls-growth"); err != nil {
		return "", err
	}
	overlay, err := writeOverlay(buildDir)
	if err != nil {
		return "", err
	}
	binary := filepath.Join(buildDir, "growth.test.exe") // Windows needs the suffix
	// Without debug information the link takes a third less. Panics still have lines.
	out, err := exec.Command("go", "test", "-c", "-vet=off", "-ldflags=-s -w", "-overlay", overlay, "-o", binary, ".").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v\n%s", err, out)
	}
	return binary, nil
})

// counting reports whether steps are counted. If not, it runs the calling test
// again in a process where they are.
func counting(t *testing.T, timeout time.Duration) bool {
	t.Helper()
	if steps != nil {
		return true
	}
	rerun(t, 1, timeout)
	return false
}

// rerun runs the calling test in that many processes that count steps, and fails
// if one of them does.
func rerun(t *testing.T, workers int, timeout time.Duration, env ...string) {
	t.Helper()
	t.Parallel()
	binary, err := countingBinary()
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			cmd := exec.Command(binary, "-test.v", "-test.run=^"+t.Name()+"$", "-test.timeout="+timeout.String())
			// The work is serial. Two threads leave one for the garbage collector.
			cmd.Env = append(os.Environ(), fmt.Sprintf("GOMAXPROCS=%d", min(2, runtime.GOMAXPROCS(0))))
			cmd.Env = append(cmd.Env, env...)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" ") {
				t.Errorf("%v\n%s", err, out)
				return
			}
			t.Logf("%s", out)
		})
	}
	group.Wait()
}

// claim reports whether this process is the first to ask for case i, and must run
// it. The file it makes takes the names of the checks once the case is done.
func claim(t *testing.T, i int) (file string, mine bool) {
	t.Helper()
	file = claimFile(os.Getenv(claimsEnv), i)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if os.IsExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return file, true
}

func claimFile(dir string, i int) string { return filepath.Join(dir, fmt.Sprint(i)) }
