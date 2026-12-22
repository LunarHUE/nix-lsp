package eval

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxAnswer bounds what one question may print.
	maxAnswer = 64 << 20
	// pollEvery is how often the child's memory is read.
	pollEvery = 200 * time.Millisecond
	// killWait is how long a killed child may keep its output open.
	killWait = 2 * time.Second
	// syncEvery is how often an interrupted repl is asked whether it is done.
	syncEvery = 300 * time.Millisecond
	// yieldAfter is how long a question runs before it gives way. Most end sooner.
	yieldAfter = 100 * time.Millisecond
)

// safeFlags go on every nix command that evaluates. The setting beats nix.conf,
// NIX_CONFIG and the flake's nixConfig, because it is on the command line.
var safeFlags = append([]string{"--option", "max-jobs", "0", "--option", "builders", ""}, buildFlags...)

// buildFlags are the safe flags of the one command that builds, for BuildHash.
var buildFlags = []string{
	"--extra-experimental-features", "nix-command flakes repl-flake",
	"--no-accept-flake-config",
	"--no-write-lock-file",
	"--option", "pure-eval", "true",
	"--option", "allow-import-from-derivation", "false",
	"--option", "allow-unsafe-native-code-during-evaluation", "false",
	"--option", "warn-dirty", "false",
}

// repoEnv points git, which nix runs, at a particular repository.
var repoEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_COMMON_DIR",
	"GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_NAMESPACE", "GIT_PREFIX",
}

// nixEnv is the environment of every nix command. The repl's history goes to
// dataDir, away from the user's own. That also hides the flake settings the user
// has trusted before, so none apply here.
func nixEnv(dataDir string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(repoEnv, name)
	})
	return append(env, "GIT_OPTIONAL_LOCKS=0", "TERM=dumb", "NO_COLOR=1",
		"NIX_DATA_HOME="+dataDir, "XDG_DATA_HOME="+dataDir)
}

var (
	// ErrMemory means the child was killed for using too much memory.
	ErrMemory = errors.New("evaluation used too much memory")
	// ErrTimeout means the child was killed for taking too long.
	ErrTimeout = errors.New("evaluation took too long")
	errEnded   = errors.New("nix ended")
	// errInterrupted means a question gave way to a more urgent one.
	errInterrupted = errors.New("evaluation was interrupted")
)

// session is one running `nix repl` that has loaded one flake. It keeps what it
// has evaluated, so a later question about the same configuration is cheap. It
// answers one question at a time and is dead after its first failure to answer.
type session struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	outEnd *os.File
	nonce  string
	asked  int // how many questions, to tell their answers apart
	files  files
	// yield, when closed, interrupts the question. Set between questions only.
	yield <-chan struct{}

	stop       chan struct{} // closed when the child has been reaped
	kill       func()
	overMemory atomic.Bool
	signalled  atomic.Bool  // interrupted at least once
	peak       atomic.Int64 // largest resident size seen, in bytes
	dead       bool
	// said is what the child printed before the first answer.
	said string
}

// startSession runs the repl on ref, or on nothing when ref is "". It returns
// before the flake has loaded.
func startSession(nix, dataDir, ref string, memory int64, f files) (*session, error) {
	args := append([]string{"repl", "--show-trace"}, safeFlags...)
	if ref != "" {
		args = append(args, ref)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(nix, args...)
	// The working directory must not have a say in what is evaluated.
	cmd.Dir = "/"
	cmd.Env = nixEnv(dataDir)
	cmd.Stdout, cmd.Stderr = w, w
	isolate(cmd)
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	s := &session{
		cmd: cmd, in: in, out: bufio.NewReaderSize(r, 64<<10), outEnd: r, files: f,
		nonce: hex.EncodeToString(nonce[:]), stop: make(chan struct{}),
	}
	s.kill = sync.OnceFunc(func() {
		killGroup(cmd)
		// A grandchild that left the group may hold the pipe open.
		time.AfterFunc(killWait, func() { r.Close() })
	})
	restrain(cmd.Process.Pid, memory)
	go func() {
		_ = cmd.Wait()
		close(s.stop)
	}()
	go s.watch(memory)
	return s, nil
}

// watch kills the child when it uses more than limit bytes of memory.
func (s *session) watch(limit int64) {
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
		used := residentBytes(s.cmd.Process.Pid)
		if used > s.peak.Load() {
			s.peak.Store(used)
		}
		if limit > 0 && used > limit {
			s.overMemory.Store(true)
			s.kill()
			return
		}
	}
}

// close ends the child and waits for it.
func (s *session) close() {
	s.dead = true
	s.kill()
	<-s.stop
	s.outEnd.Close()
}

// define gives a name in the repl a value. A failure leaves the old value, and
// ends up in what ask reads next.
func (s *session) define(name, expr string) {
	_, _ = io.WriteString(s.in, name+" = "+expr+"\n")
}

// ask evaluates expr, which must be one line, and decodes its JSON form into
// result. The error is an
// *Error when the evaluation failed, or errInterrupted. After any other error the
// session is dead.
func (s *session) ask(ctx context.Context, expr string, result any) error {
	if s.dead {
		return errEnded
	}
	stop := context.AfterFunc(ctx, s.kill)
	defer stop()

	// Printed text can only be an answer when it starts with the nonce, which the
	// evaluated code never sees.
	s.asked++
	mark := fmt.Sprintf("%s%d", s.nonce, s.asked)
	begin, end := `"`+mark+"R", `"`+mark+`E"`
	_, _ = fmt.Fprintf(s.in, "%s\" + builtins.toJSON (%s)\n%s\n", begin, expr, end)
	defer s.interruptible(end)()
	var said strings.Builder
	answer, found := "", false
	size := 0
	for {
		line, err := s.out.ReadString('\n')
		size += len(line)
		if size > maxAnswer {
			err = errors.New("the answer is too long")
		}
		if err != nil {
			said.WriteString(line)
			return s.fail(ctx, said.String(), err)
		}
		line = strings.TrimRight(plain(line), "\r\n")
		if line == end {
			break
		}
		if strings.HasPrefix(line, begin) {
			answer, found = line, true
			continue
		}
		if strings.HasPrefix(line, `"`+s.nonce) {
			continue // a late mark of an earlier question
		}
		if said.Len() < 1<<20 {
			said.WriteString(line + "\n")
		}
	}
	if !found {
		if s.signalled.Load() && interruptedLine.MatchString(said.String()) {
			return errInterrupted
		}
		return parseError(said.String(), s.files)
	}
	s.said = said.String()
	text, ok := unquoteNix(answer)
	if !ok {
		return &Error{Message: "nix gave an answer that nixls cannot read", Trace: ""}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal([]byte(text[len(mark)+1:]), result); err != nil {
		return &Error{Message: "nix gave an answer that nixls cannot read"}
	}
	return nil
}

// interruptedLine is what nix prints after a signal.
var interruptedLine = regexp.MustCompile(`error: interrupted by the user`)

// interruptible interrupts the question when s.yield is closed, until the
// function it returns is called. The signal may hit the line that prints end, so
// that line is sent again until it gets through.
func (s *session) interruptible(end string) (stop func()) {
	if s.yield == nil {
		return func() {}
	}
	answered, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-answered:
			return
		case <-time.After(yieldAfter):
		}
		select {
		case <-answered:
			return
		case <-s.yield:
		}
		s.signalled.Store(true)
		interrupt(s.cmd)
		for {
			select {
			case <-answered:
				return
			case <-s.stop:
				return
			case <-time.After(syncEvery):
				_, _ = io.WriteString(s.in, end+"\n")
			}
		}
	}()
	return func() { close(answered); <-finished }
}

// fail says why the child stopped answering, and makes sure it is gone.
func (s *session) fail(ctx context.Context, said string, err error) error {
	s.close()
	switch {
	case s.overMemory.Load():
		return ErrMemory
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ErrTimeout
	case ctx.Err() != nil:
		return ctx.Err()
	}
	said = strings.TrimSpace(plain(said))
	low := strings.ToLower(said)
	if strings.Contains(low, "out of memory") || strings.Contains(low, "bad_alloc") || strings.Contains(low, "cannot allocate memory") {
		return ErrMemory
	}
	if s.signalled.Load() && errors.Is(err, io.EOF) {
		// The signal came just when nix had finished, and ended the repl.
		return errInterrupted
	}
	if errorLine.MatchString(said) || strings.Contains(said, "\nerror:") {
		// The flake did not load.
		return parseError(said, s.files)
	}
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %v", errEnded, s.cmd.ProcessState)
	}
	return fmt.Errorf("%w: %v", errEnded, err)
}
