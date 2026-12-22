package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Under the name nix, the test binary is a nix that takes its answers from files in
// the directory of that name: <question>.json is an answer, <question>.err an error,
// and <question>.do an action. It writes its arguments to the file "log". The name
// says which directory, and not the environment, so that tests can run in parallel.
func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		return // Nix does not run there
	}
	if filepath.Base(os.Args[0]) == "nix" {
		fakeNix(filepath.Dir(os.Args[0]))
		return
	}
	os.Exit(m.Run())
}

var questionName = regexp.MustCompile(libName + `\.(\w+)`)

func fakeNix(dir string) {
	read := func(name string) string {
		text, _ := os.ReadFile(filepath.Join(dir, name))
		return string(text)
	}
	log := func(line string) {
		f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	args, _ := json.Marshal(os.Args[1:])
	log("run " + string(args))
	wd, _ := os.Getwd()
	log("env " + wd + " " + os.Getenv("NIX_DATA_HOME") + " " + os.Getenv("GIT_DIR"))
	if os.Args[1] == "flake" {
		if text := read("metadata.err"); text != "" {
			fmt.Fprintln(os.Stderr, text)
			os.Exit(1)
		}
		fmt.Printf(`{"path":%q}`, store)
		return
	}
	if os.Args[1] == "build" || os.Args[1] == "beat" {
		fakeBuild(dir, read)
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	fmt.Println("Nix 9.9\nType :? for help.")
	for in.Scan() {
		line := in.Text()
		if nonce, ok := strings.CutSuffix(line, `E"`); ok {
			fmt.Printf("\x1b[35;1m%sE\"\x1b[0m\n\n", nonce)
			continue
		}
		nonce, expr, ok := strings.Cut(line, `R" + builtins.toJSON (`)
		if !ok {
			continue
		}
		question := "other"
		switch {
		case strings.Contains(expr, "currentSystem"):
			question = "probe"
		case expr == "1)":
			question = "load"
		case strings.HasPrefix(expr, "{ nixos"):
			question = "hosts"
		default:
			if m := questionName.FindStringSubmatch(expr); m != nil {
				question = m[1]
			}
		}
		hashAnswer := ""
		if question == "other" {
			question, hashAnswer = hashQuestion(expr)
		}
		log("ask " + question)
		switch read(question + ".do") {
		case "hang":
			time.Sleep(time.Minute)
		case "die":
			os.Exit(3)
		case "work":
			// Like nix, it can be interrupted and goes on where it was.
			stop := make(chan os.Signal, 1)
			signal.Notify(stop, os.Interrupt)
			released := false
			for !released {
				select {
				case <-stop:
					fmt.Println("error: interrupted by the user")
					released = true
				case <-time.After(5 * time.Millisecond):
					if released = read("release") != ""; released {
						fmt.Printf(`%sR\"done\""`+"\n", nonce)
					}
				}
			}
			continue
		case "eat", "eat once":
			if read("ate") != "" {
				break
			}
			if read(question+".do") == "eat once" {
				_ = os.WriteFile(filepath.Join(dir, "ate"), []byte("x"), 0o644)
			}
			var kept [][]byte
			for {
				b := make([]byte, 8<<20)
				for i := range b {
					b[i] = 1
				}
				kept = append(kept, b)
				time.Sleep(5 * time.Millisecond)
				runtime.KeepAlive(kept)
			}
		case "slow":
			time.Sleep(200 * time.Millisecond)
		}
		if text := read(question + ".err"); text != "" {
			fmt.Println(text)
			continue
		}
		answer := read(question + ".json")
		switch {
		case answer != "":
		case hashAnswer != "":
			answer = hashAnswer
		case question == "probe":
			answer = "false"
		case question == "check":
			answer = `"/nix/store/x.drv"`
		default:
			answer = "1"
		}
		// Evaluated code can print, but not with the nonce.
		fmt.Println("trace: \"0000R[]\"")
		quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "${", `\${`).Replace(answer)
		fmt.Printf("\x1b[35;1m%sR%s\"\x1b[0m\n\n", nonce, quoted)
	}
}

type fake struct {
	t   *testing.T
	dir string
	cfg Config
}

func newFake(t *testing.T) *fake {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	dir, root := t.TempDir(), t.TempDir()
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	nix := filepath.Join(dir, "nix")
	if err := os.Symlink(exe, nix); err != nil {
		t.Fatal(err)
	}
	f := &fake{t: t, dir: dir, cfg: Config{
		Nix: nix, Root: root, DataDir: filepath.Join(dir, "data"), Memory: 1 << 30, Timeout: 20 * time.Second, Idle: time.Minute,
	}}
	f.file("flake.nix", "{ outputs = _: { }; }")
	f.answer("hosts.json", `{"nixosConfigurations":["b","a b"],"homeConfigurations":["me"],"darwinConfigurations":[]}`)
	return f
}

func (f *fake) answer(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) file(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.cfg.Root, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) engine() *Engine {
	e := New(f.cfg)
	f.t.Cleanup(e.Close)
	return e
}

func (f *fake) log(prefix string) []string {
	text, _ := os.ReadFile(filepath.Join(f.dir, "log"))
	return slices.DeleteFunc(strings.Split(string(text), "\n"), func(line string) bool {
		return line == "" || !strings.HasPrefix(line, prefix)
	})
}

var box = Host{"nixosConfigurations", "box"}

func TestHosts(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	got, err := f.engine().Hosts(t.Context())
	want := []Host{{"nixosConfigurations", "b"}, {"nixosConfigurations", "a b"}, {"homeConfigurations", "me"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestEveryRunIsRestricted(t *testing.T) {
	f := newFake(t)
	t.Setenv("GIT_DIR", "/elsewhere")
	if _, err := f.engine().Hosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	runs := f.log("run ")
	if len(runs) != 3 {
		t.Fatalf("runs: %q, want the probe, the metadata and the session", runs)
	}
	for _, run := range runs {
		var args []string
		if err := json.Unmarshal([]byte(strings.TrimPrefix(run, "run ")), &args); err != nil {
			t.Fatal(err)
		}
		joined := " " + strings.Join(args, " ") + " "
		for _, want := range []string{
			" --no-accept-flake-config ", " --no-write-lock-file ", " --option pure-eval true ",
			" --option allow-import-from-derivation false ", " --option max-jobs 0 ", " --option builders  ",
			" --option allow-unsafe-native-code-during-evaluation false ",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("%v lacks%s", args, want)
			}
		}
		if strings.Contains(joined, "impure") || strings.Contains(joined, " build ") {
			t.Errorf("runs %v", args)
		}
	}
	for _, env := range f.log("env ") {
		if want := "env / " + f.cfg.DataDir + " "; env != want {
			t.Errorf("environment %q, want %q", env, want)
		}
	}
}

func TestImpureNixIsRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("probe.json", "true")
	e := f.engine()
	for range 2 {
		if _, err := e.Hosts(t.Context()); err == nil || !strings.Contains(err.Error(), "pure") {
			t.Fatalf("got %v", err)
		}
		e.Refresh(t.Context())
	}
	if runs := f.log("run "); len(runs) != 1 {
		t.Errorf("the flake was touched: %q", runs)
	}
}

func TestOneSessionAnswersAll(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("option.json", `{"found":true,"loc":["a"],"rest":[],"type":"string","hasDefault":true,"default":null,"prio":50,"set":true,"hasValue":true,"value":"x",
		"definitions":[{"file":"`+store+`/host.nix","prio":50,"value":"x"}],"declarations":["/nix/store/9999456789abcdfghijklmnpqrsvwxyz-source/nixos/x.nix"]}`)
	e := f.engine()
	for range 3 {
		o, err := e.Option(t.Context(), box, []string{"a"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if o.Value != `"x"` || o.Default != "null" || !o.Set || o.Priority != 50 || o.Declarations[0] != "nixos/x.nix" {
			t.Fatalf("got %+v", o)
		}
		if d := o.Definitions[0]; d.File != filepath.Join(f.cfg.Root, "host.nix") || d.Name != "./host.nix" || d.Value != `"x"` {
			t.Fatalf("got %+v", d)
		}
	}
	if err := e.Check(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	if n := len(f.log("run ")); n != 3 {
		t.Errorf("%d runs of nix, want 3", n)
	}
	if n := len(f.log("ask option")); n != 1 {
		t.Errorf("asked %d times about one option", n)
	}
}

func TestErrorsAreReadAndKept(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("check.err", "error:\n       … while x\n         at "+store+"/host.nix:3:4:\n\n       error: boom\n")
	e := f.engine()
	for range 2 {
		var failure *Error
		err := e.Check(t.Context(), box)
		if !errors.As(err, &failure) || failure.Message != "boom" || failure.File != filepath.Join(f.cfg.Root, "host.nix") || failure.Line != 3 {
			t.Fatalf("got %#v", err)
		}
	}
	if n := len(f.log("ask check")); n != 1 {
		t.Errorf("checked %d times", n)
	}
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Errorf("the session did not survive the error: %v", err)
	}
}

func TestFlakeThatDoesNotLoad(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("metadata.err", "error: syntax error, unexpected ';'\n       at "+f.cfg.Root+"/flake.nix:1:9:\n")
	var failure *Error
	if err := f.engine().Check(t.Context(), box); !errors.As(err, &failure) || failure.Line != 1 || failure.File == "" {
		t.Fatalf("got %#v", err)
	}
}

// The tests of the memory limit do not run in parallel. Their children grow to
// 150 MB, which would come on top of what the real nix needs.
func TestMemoryLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nothing runs there")
	}
	f := newFake(t)
	f.cfg.Memory = 150 << 20
	f.answer("check.do", "eat")
	e := f.engine()
	err := e.Check(t.Context(), box)
	if !errors.Is(err, ErrMemory) || !strings.Contains(err.Error(), "150 MB") {
		t.Fatalf("got %v", err)
	}
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Errorf("no new child after the kill: %v", err)
	}
	// A second kill for the same files is enough.
	other := Host{"nixosConfigurations", "other"}
	if err := e.Check(t.Context(), other); !errors.Is(err, ErrMemory) {
		t.Fatalf("got %v", err)
	}
	runs := len(f.log("run "))
	if _, err := e.Option(t.Context(), other, []string{"a"}, ""); !errors.Is(err, ErrMemory) {
		t.Fatalf("got %v", err)
	}
	if n := len(f.log("run ")); n != runs {
		t.Errorf("started again after two kills")
	}
}

// Listing the home-manager users can be what uses the memory.
func TestMemoryLimitWhileListingUsers(t *testing.T) {
	f := newFake(t)
	f.cfg.Memory = 150 << 20
	f.answer("option.json", `{"found":false}`)
	f.answer("users.do", "eat")
	if _, err := f.engine().Option(t.Context(), box, []string{"a"}, ""); !errors.Is(err, ErrMemory) {
		t.Fatalf("got %v", err)
	}
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.cfg.Timeout = 300 * time.Millisecond
	f.answer("check.do", "hang")
	if err := f.engine().Check(t.Context(), box); !errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v", err)
	}
}

// Tidying up after a change once took the place of the first check, which then had
// to start again.
func TestChangeDoesNotInterruptTheCheck(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("check.do", "work")
	e := f.engine()
	for i := range 4 {
		f.file("host.nix", strings.Repeat(" ", i+1))
		f.answer("release", "")
		e.Refresh(t.Context())
		time.AfterFunc(3*yieldAfter, func() { _ = os.WriteFile(filepath.Join(f.dir, "release"), []byte("x"), 0o644) })
		if err := e.Check(t.Context(), box); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.log("ask check")); n != 4 {
		t.Errorf("4 checks were asked %d times", n)
	}
}

func TestChangeCancelsStaleWork(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("check.do", "hang")
	e := f.engine()
	done := make(chan error, 1)
	go func() { done <- e.Check(context.Background(), box) }()
	waitFor(t, func() bool { return len(f.log("ask check")) == 1 })
	if e.Refresh(t.Context()) {
		t.Fatal("nothing changed")
	}
	f.file("host.nix", "{ }")
	f.answer("check.do", "")
	if !e.Refresh(t.Context()) {
		t.Fatal("the change was missed")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the old check still runs")
	}
	if err := e.Check(t.Context(), box); err != nil {
		t.Fatal(err)
	}
}

func TestResultsComeBackWithTheFiles(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	f := newFake(t)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if _, err := git(t.Context(), f.cfg.Root, args...); err != nil {
			t.Fatal(err)
		}
	}
	e := f.engine()
	check := func(want int) {
		t.Helper()
		e.Refresh(t.Context())
		if err := e.Check(t.Context(), box); err != nil {
			t.Fatal(err)
		}
		if n := len(f.log("ask check")); n != want {
			t.Errorf("checked %d times, want %d", n, want)
		}
	}
	check(1)
	f.file("flake.nix", "{ }")
	check(2)
	f.file("flake.nix", "{ outputs = _: { }; }")
	check(2)
	f.file("untracked.nix", "{ }") // nix does not see it either
	check(2)
}

func TestCrashIsReportedAndFollowedByANewChild(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	e := f.engine()
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.answer("check.do", "die")
	if err := e.Check(t.Context(), box); !errors.Is(err, errEnded) {
		t.Fatalf("got %v", err)
	}
	f.answer("check.do", "")
	e.Refresh(t.Context())
	if err := e.Check(t.Context(), box); err != nil {
		t.Fatal(err)
	}
}

func TestIdleChildLeaves(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.cfg.Idle = 50 * time.Millisecond
	e := f.engine()
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		if e.lane.acquire(t.Context(), priorityAsk) != nil {
			return false
		}
		defer e.lane.release()
		return e.sess == nil
	})
}

func TestCloseLeavesNoChild(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.answer("check.do", "hang")
	e := f.engine()
	go func() { _ = e.Check(context.Background(), box) }()
	waitFor(t, func() bool { return len(f.log("ask check")) == 1 })
	started := time.Now()
	e.Close()
	if d := time.Since(started); d > 5*time.Second {
		t.Errorf("close took %v", d)
	}
	if e.sess != nil {
		t.Error("the child is still there")
	}
}

func TestLaneOrder(t *testing.T) {
	var l lane
	if err := l.acquire(t.Context(), priorityList); err != nil {
		t.Fatal(err)
	}
	order := make(chan int, 3)
	for i, priority := range []int{priorityList, priorityCheck, priorityAsk} {
		go func() {
			_ = l.acquire(context.Background(), priority)
			order <- priority
			l.release()
		}()
		waitFor(t, func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.waiting) == i+1 })
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if l.acquire(ctx, priorityAsk) == nil {
		t.Error("a cancelled caller got the lane")
	}
	l.release()
	for _, want := range []int{priorityAsk, priorityCheck, priorityList} {
		if got := <-order; got != want {
			t.Errorf("got %d, want %d", got, want)
		}
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited too long")
		}
	}
}

func TestSourceRef(t *testing.T) {
	for want, s := range map[string]source{
		"git+file:///a/b":                         {top: "/a/b", git: true},
		"git+file:///a%20%3F%23%5E%22$%7Bx%7D%0A": {top: "/a ?#^\"${x}\n", git: true},
		"git+file:///a?dir=sub%2Fx%20y%26rev%3D1": {top: "/a", dir: "sub/x y&rev=1", git: true},
		"path:/a%20b":                             {top: "/a b"},
	} {
		if got := s.ref(""); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if got := (source{top: "/a", git: true}).ref("abc"); got != "git+file:///a?rev=abc&shallow=1" {
		t.Error(got)
	}
}

func TestQuestionInterruptsACheck(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no signals")
	}
	f := newFake(t)
	f.answer("check.do", "work")
	e := f.engine()
	done := make(chan error, 1)
	go func() { done <- e.Check(context.Background(), box) }()
	waitFor(t, func() bool { return len(f.log("ask check")) == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := e.Hosts(ctx); err != nil {
		t.Fatalf("the question waited for the check: %v", err)
	}
	waitFor(t, func() bool { return len(f.log("ask check")) == 2 })
	f.answer("release", "x")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := len(f.log("run ")); n != 3 {
		t.Errorf("%d runs of nix: the session was lost", n)
	}
}

func TestMemoryOfEarlierQuestionsIsGivenBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nothing runs there")
	}
	f := newFake(t)
	f.cfg.Memory = 150 << 20
	e := f.engine()
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.answer("check.do", "eat once")
	if err := e.Check(t.Context(), box); err != nil {
		t.Fatalf("a used session was too large, and there was no try with a new one: %v", err)
	}
}
