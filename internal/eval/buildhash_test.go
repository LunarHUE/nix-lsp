package eval

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	hashFunction = regexp.MustCompile(`^` + hashLibName + `\.(\w+)`)
	askedOutput  = regexp.MustCompile(outName + `(\w+)`)
	askedIndex   = regexp.MustCompile(`\\"index\\":(\d+)`)
)

// hashQuestion names a question of buildhash.go, such as names-packages, match or
// fix-0, and gives its answer when there is no file.
func hashQuestion(expr string) (question, answer string) {
	m := hashFunction.FindStringSubmatch(expr)
	if m == nil {
		return "other", ""
	}
	switch m[1] {
	case "names":
		return "names-" + askedOutput.FindStringSubmatch(expr)[1], "[]"
	case "size":
		return "size", "0"
	case "fix":
		return "fix-" + askedIndex.FindStringSubmatch(expr)[1], "{}"
	}
	return m[1], "[]"
}

// fakeBuild says what is in build.err, or in <name of the derivation>.err, and
// fails. Without one it succeeds. With build.do it starts another process, and both
// stay until they are killed.
func fakeBuild(dir string, read func(string) string) {
	if os.Args[1] == "beat" {
		for {
			f, _ := os.OpenFile(filepath.Join(dir, "beats"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			_, _ = f.WriteString("x")
			f.Close()
			time.Sleep(5 * time.Millisecond)
		}
	}
	if read("build.do") != "" {
		_ = exec.Command(os.Args[0], "beat").Start()
		time.Sleep(time.Minute)
	}
	name := strings.TrimSuffix(filepath.Base(os.Args[len(os.Args)-1]), "^*")
	text := read(name + ".err")
	if text == "" {
		text = read("build.err")
	}
	if text != "" {
		fmt.Fprint(os.Stderr, text)
		os.Exit(1)
	}
}

const rightHash = "sha256-mGKxBRU5TPgdmiSx0DHEd0Ys8gsVD/YdBfbDdSVpC3U="

func drvName(n int) string {
	return fmt.Sprintf("%s-deps-%d.drv", strings.Repeat(fmt.Sprint(n), 32), n)
}

func complaint(drv, specified, got string) string {
	return "error: hash mismatch in fixed-output derivation '/nix/store/" + drv + "':\n" +
		"         specified: " + specified + "\n            got:    " + got + "\n"
}

// hashFake is a flake whose packages p0, p1 and so on are written in package.nix.
// Package n is downloaded by the derivation drvName(n).
func hashFake(t *testing.T, packages int) (*fake, HashQuery) {
	t.Helper()
	f := newFake(t)
	f.file("package.nix", "{ }")
	var names []string
	var matches []map[string]any
	for n := range packages {
		names = append(names, fmt.Sprintf("p%d", n))
		matches = append(matches, map[string]any{"index": n, "files": []string{store + "/package.nix"}})
		f.answer(fmt.Sprintf("fix-%d.json", n), `{"hash":"`+staleHash+`","drv":"/nix/store/`+drvName(n)+`"}`)
	}
	if packages > 0 {
		for name, value := range map[string]any{"names-packages.json": names, "match.json": matches} {
			text, _ := json.Marshal(value)
			f.answer(name, string(text))
		}
	}
	return f, HashQuery{
		Attr: "vendorHash", Written: staleHash, Known: true, File: filepath.Join(f.cfg.Root, "package.nix"),
		Marks: []Mark{{"version", 3, 3}},
	}
}

func sri(digest []byte) string { return "sha256-" + base64.StdEncoding.EncodeToString(digest) }

func TestBuildHash(t *testing.T) {
	t.Parallel()
	for _, attr := range []string{"vendorHash", "cargoHash", "npmDepsHash"} {
		f, q := hashFake(t, 1)
		q.Attr = attr
		f.answer("build.err", "warning: something\n"+complaint(drvName(0), wrongHash, rightHash))
		got, err := f.engine().BuildHash(t.Context(), q)
		if err != nil || sri(got) != rightHash {
			t.Errorf("%s: got %s, %v", attr, sri(got), err)
		}
	}
}

// The build may start builders, and nothing else is looser than in an evaluation.
func TestBuildIsRestricted(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 1)
	f.answer("build.err", complaint(drvName(0), wrongHash, rightHash))
	if _, err := f.engine().BuildHash(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	runs := f.log(`run ["build"`)
	if len(runs) != 1 {
		t.Fatalf("%d builds: %q", len(runs), runs)
	}
	var args []string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(runs[0], "run ")), &args); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--no-link", "--no-accept-flake-config", "--no-write-lock-file", "--option pure-eval true",
		"--option allow-import-from-derivation false",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s in %s", want, joined)
		}
	}
	if strings.Contains(joined, "sandbox") || strings.Contains(joined, "max-jobs") || args[len(args)-1] != "/nix/store/"+drvName(0)+"^*" {
		t.Errorf("ran %s", joined)
	}
}

func TestBuildHashFailures(t *testing.T) {
	t.Parallel()
	good := complaint(drvName(0), wrongHash, rightHash)
	other := complaint(strings.Repeat("9", 32)+"-source.drv", staleHash, rightHash)
	for name, test := range map[string]struct {
		packages int
		answers  map[string]string
		want     string
	}{
		"no package":       {0, nil, "no package of this flake uses this vendorHash. Add the package to packages." + System() + " in flake.nix and save it first"},
		"in another file":  {1, map[string]string{"match.json": `[{"index":0,"files":["/nix/store/x/package.nix"]}]`}, "no package of this flake"},
		"replaced hash":    {1, map[string]string{"fix-0.json": `{"hash":"` + rightHash + `","drv":"/nix/store/` + drvName(0) + `"}`}, "no package of this flake"},
		"another builder":  {1, map[string]string{"fix-0.json": "{}"}, "no download that belongs to this vendorHash"},
		"broken packages":  {1, map[string]string{"match.err": "error: attribute 'x' missing"}, "no package that evaluates uses this vendorHash. Fix this first: attribute 'x' missing"},
		"broken flake":     {1, map[string]string{"load.err": "error: syntax error"}, "the flake does not evaluate: syntax error"},
		"broken package":   {1, map[string]string{"fix-0.err": "error: undefined variable 'x'"}, "the package does not evaluate: undefined variable 'x'"},
		"two hashes":       {2, map[string]string{drvName(0) + ".err": good, drvName(1) + ".err": complaint(drvName(1), wrongHash, staleHash)}, "several packages use this vendorHash, but they need different ones"},
		"many packages":    {maxDownloads + 1, nil, "more than 4 packages use this vendorHash"},
		"old source":       {1, map[string]string{"build.err": other}, "Update the source hash first, then vendorHash"},
		"two complaints":   {1, map[string]string{"build.err": good + other}, "Update the source hash first"},
		"two answers":      {1, map[string]string{"build.err": good + complaint(drvName(0), wrongHash, staleHash)}, "cannot read what nix said"},
		"not our hash":     {1, map[string]string{"build.err": complaint(drvName(0), staleHash, rightHash)}, "cannot read what nix said"},
		"not SRI":          {1, map[string]string{"build.err": complaint(drvName(0), wrongHash, "sha256:0hynd4rbkbplxzl2a8wb3r8z0h17z2alhhdsam78g3vgzpzg0d43")}, "cannot read what nix said"},
		"short hash":       {1, map[string]string{"build.err": complaint(drvName(0), wrongHash, "sha256-AAAA")}, "cannot read what nix said"},
		"no answer":        {1, map[string]string{"build.err": strings.Split(good, "            got")[0]}, "cannot read what nix said"},
		"printed by build": {1, map[string]string{"build.err": "error: Cannot build 'x'.\n       > " + strings.ReplaceAll(good, "\n", "\n       > ") + "\n       > no network\n"}, "could not be downloaded: no network"},
		"secret":           {1, map[string]string{"build.err": "error: x\n   > https://me:hunter2@example.org failed\n"}, "may hold a secret"},
		"accepted":         {1, nil, "nix accepted a wrong hash"},
		"no derivation":    {1, map[string]string{"fix-0.json": `{"hash":"` + staleHash + `","drv":"--option"}`}, "no usable name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, q := hashFake(t, test.packages)
			for file, text := range test.answers {
				f.answer(file, text)
			}
			got, err := f.engine().BuildHash(t.Context(), q)
			if err == nil || !strings.Contains(err.Error(), test.want) || got != nil {
				t.Errorf("got %x, %v, want %s", got, err, test.want)
			}
			if name == "secret" && strings.Contains(err.Error(), "hunter2") {
				t.Error("showed a password")
			}
		})
	}
}

// Packages that share a hash and need the same one are no problem.
func TestBuildHashOfTwoPackages(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 2)
	for n := range 2 {
		f.answer(drvName(n)+".err", complaint(drvName(n), wrongHash, rightHash))
	}
	if got, err := f.engine().BuildHash(t.Context(), q); err != nil || sri(got) != rightHash {
		t.Errorf("got %s, %v", sri(got), err)
	}
	if runs := f.log(`run ["build"`); len(runs) != 2 {
		t.Errorf("%d builds, want 2", len(runs))
	}
}

// Nix has the source of the version before under the old hash and would use it.
func TestBuildHashChecksStoredSource(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 1)
	source, _ := json.Marshal(f.dir)
	check := strings.Repeat("7", 32) + "-nixls-check.drv"
	f.answer("fix-0.json", `{"hash":"`+staleHash+`","drv":"/nix/store/`+drvName(0)+`","source":`+string(source)+`,"sourceDrv":"/nix/store/`+check+`"}`)
	f.answer(check+".err", complaint(check, staleHash, rightHash))
	f.answer(drvName(0)+".err", complaint(drvName(0), wrongHash, rightHash))
	if _, err := f.engine().BuildHash(t.Context(), q); err == nil || !strings.Contains(err.Error(), "Update the source hash first") {
		t.Errorf("got %v", err)
	}
	if runs := f.log(`run ["build"`); len(runs) != 1 {
		t.Errorf("%d builds, want only the source", len(runs))
	}
	f.answer(check+".err", "")
	if got, err := f.engine().BuildHash(t.Context(), q); err != nil || sri(got) != rightHash {
		t.Errorf("a good source gave %s, %v", sri(got), err)
	}
}

func TestLikelyPackageComesFirst(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 1)
	q.Likely, q.Single = []string{"p0"}, true
	f.answer("names-packages.json", `["a","b","p0"]`)
	f.answer("build.err", complaint(drvName(0), wrongHash, rightHash))
	if _, err := f.engine().BuildHash(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if asked := f.log("ask match"); len(asked) != 1 {
		t.Errorf("looked %d times, want once", len(asked))
	}
}

func TestLongBuildOutput(t *testing.T) {
	t.Parallel()
	good := complaint(drvName(0), wrongHash, rightHash)
	f, q := hashFake(t, 1)
	f.answer("build.err", strings.Repeat("noise\n", 1<<20)+good)
	if got, err := f.engine().BuildHash(t.Context(), q); err != nil || sri(got) != rightHash {
		t.Errorf("got %s, %v", sri(got), err)
	}
	var out tail
	for range 100 {
		_, _ = out.Write([]byte(strings.Repeat("x", 10_000)))
	}
	_, _ = out.Write([]byte(good))
	if len(out.kept) > maxBuildOutput || cap(out.kept) > 4*maxBuildOutput {
		t.Errorf("kept %d of %d bytes", len(out.kept), cap(out.kept))
	}
	if out.String() != strings.SplitN(good, "\n", 2)[1] {
		t.Errorf("a line without its start was kept: %.80q", out.String())
	}
}

// Cancelling stops nix and what it started, and other questions are answered while
// the build runs.
func TestCancelStopsBuild(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 1)
	f.answer("build.do", "hang")
	e := f.engine()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.BuildHash(ctx, q)
		done <- err
	}()
	beats := func() int64 {
		info, err := os.Stat(filepath.Join(f.dir, "beats"))
		if err != nil {
			return 0
		}
		return info.Size()
	}
	for end := time.Now().Add(10 * time.Second); beats() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the build never started")
		}
	}
	if _, err := e.Hosts(t.Context()); err != nil {
		t.Errorf("a question during the build: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	time.Sleep(50 * time.Millisecond) // a write may be under way
	before := beats()
	time.Sleep(200 * time.Millisecond)
	if after := beats(); after != before {
		t.Error("a process of the build is still running")
	}
}

// Cancelling also ends a search that hangs, long before its own limit.
func TestCancelStopsSearch(t *testing.T) {
	t.Parallel()
	f, q := hashFake(t, 1)
	f.answer("match.do", "work")
	e := f.engine()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel)
	if _, err := e.BuildHash(ctx, q); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	// A more urgent question would interrupt the search itself, so this one is not.
	f.answer("match.do", "")
	f.answer("build.err", complaint(drvName(0), wrongHash, rightHash))
	within, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if _, err := e.BuildHash(within, q); err != nil {
		t.Errorf("the search still holds nix: %v", err)
	}
}

func TestTracked(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	f := newFake(t)
	e := f.engine()
	path := filepath.Join(f.cfg.Root, "*[a] b.nix")
	f.file("*[a] b.nix", "{ }")
	if !e.Tracked(t.Context(), path) {
		t.Error("without git every file counts")
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "flake.nix"}} {
		if _, err := git(t.Context(), f.cfg.Root, args...); err != nil {
			t.Fatal(err)
		}
	}
	if e.Tracked(t.Context(), path) {
		t.Error("git does not know the file")
	}
	if _, err := git(t.Context(), f.cfg.Root, "--literal-pathspecs", "add", "--", "*[a] b.nix"); err != nil {
		t.Fatal(err)
	}
	if !e.Tracked(t.Context(), path) {
		t.Error("git knows the file")
	}
}

// hashFixture has builders that work like those of nixpkgs, as far as the search
// looks at them.
const hashFixture = `{
  outputs = { self }: let
    names = builtins.fromJSON (builtins.readFile ./names.json);
    make = args: let drv = derivation ({ name = args.name or "x"; system = "none"; builder = "x"; outputHashMode = "recursive"; } // args); in
      drv // { overrideAttrs = f: make (args // f args); };
    package = { hash, ... }@args: args // {
      npmDeps = make { name = "deps"; outputHash = hash; outputHashAlgo = "sha256"; };
    };
    build = path: package (import path);
    each = value: { ${builtins.head names} = value; };
    all = value: builtins.listToAttrs (map (name: { inherit name value; }) names);
  in {
    packages.SYSTEM = { broken = {}.nope; throws = throw "no"; none = null; } // all (build (./. + "/dir \"a\" \${b}/package.nix"));
    checks.SYSTEM.checked = build ./checked.nix;
    devShells.SYSTEM = { bad = {}.nope; } // each { nativeBuildInputs = [ {}.nope (build ./shell.nix) ]; };
    nixosConfigurations.box.config.environment.systemPackages = [ (throw "no") (build ./host.nix) ];
    nixls__hash = throw "an output cannot replace the library";
  };
}
`

// TestRealHashSearch looks for packages with the installed nix but without nixpkgs.
func TestRealHashSearch(t *testing.T) {
	t.Parallel()
	_, root := realEngine(t, "it's a \"flake\" ${x}")
	const text = "{\n  hash = \"" + staleHash + "\";\n  version = \"1\";\n}\n"
	odd := `dir "a" ${b}/package.nix`
	hostile := append([]string{`"; }) (throw "x`, "a\nb"}, hostileNames...)
	names, _ := json.Marshal(slices.DeleteFunc(hostile, func(name string) bool { return name == "" }))
	for name, content := range map[string]string{
		"flake.nix": strings.ReplaceAll(hashFixture, "SYSTEM", System()), "names.json": string(names),
		odd: text, "checked.nix": text, "shell.nix": text, "host.nix": text, "unused.nix": text,
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := git(t.Context(), root, "add", "."); err != nil {
		t.Fatal(err)
	}
	e := New(Config{Nix: mustLook(t), Root: root, DataDir: t.TempDir(), Memory: 2 << 30, Timeout: time.Minute, Idle: time.Minute})
	t.Cleanup(e.Close)
	for _, file := range []string{odd, "checked.nix", "shell.nix", "host.nix"} {
		got, err := e.findDownloads(t.Context(), HashQuery{
			Attr: "npmDepsHash", Written: staleHash, Known: true, File: filepath.Join(root, file),
			Marks: []Mark{{`x"; ${y}`, 1, 1}, {"version", 3, 3}}, Likely: hostile, Host: box,
		})
		if err != nil || len(got) != 1 || !drvPath.MatchString(got[0].Drv) || got[0].Hash != staleHash {
			t.Errorf("%s: got %+v, %v", file, got, err)
		}
	}
	_, err := e.findDownloads(t.Context(), HashQuery{
		Attr: "npmDepsHash", File: filepath.Join(root, "unused.nix"), Marks: []Mark{{"version", 3, 3}}, Host: box,
	})
	if err == nil || !strings.Contains(err.Error(), "no package") {
		t.Errorf("a file that nothing uses gave %v", err)
	}
}

func mustLook(t *testing.T) string {
	t.Helper()
	nix, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("no nix")
	}
	return nix
}
