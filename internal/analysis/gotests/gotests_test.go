package gotests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const mark = "▮"

// goFiles are two packages and a few names that count as known, but are no tests.
var goFiles = map[string]string{
	"go.mod":                 "module example.com/m\n",
	"tools/a/a_test.go":      "package a\n\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\nfunc TestThree(t *testing.T) {}\nfunc TestShared(t *testing.T) {}\n",
	"tools/b/b_test.go":      "package b\n\nfunc TestShared(t *testing.T) {}\nfunc FuzzB(f *testing.F) {}\nfunc (s *Suite) TestMethod() {}\n",
	"tools/b/c/c_test.go":    "package c\n\nfunc TestDeep(t *testing.T) {}\n",
	"tools/a/a.go":           "package a\n\nfunc TestInPlainFile() {}\n",
	"node_modules/x_test.go": "package x\n\nfunc TestIgnored(t *testing.T) {}\n",
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stateOf(t *testing.T, root string) *project.State {
	t.Helper()
	k := project.NewKeeper(nil)
	t.Cleanup(k.Close)
	k.Start(root)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := k.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	return k.State()
}

func analyze(t *testing.T, src string) (*syntax.Tree, *scopes.File) {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Root().HasError() {
		t.Fatalf("does not parse: %s", src)
	}
	return tree, scopes.Analyze(tree)
}

// workspace has the Go files, more files, and src as nix/a.nix.
func workspace(t *testing.T, src string, more map[string]string) *project.State {
	t.Helper()
	root := t.TempDir()
	write(t, root, goFiles)
	write(t, root, more)
	write(t, root, map[string]string{"flake.nix": "{ outputs = _: { }; }", "nix/a.nix": src})
	return stateOf(t, root)
}

func check(t *testing.T, src string, more map[string]string) (found []string) {
	t.Helper()
	state := workspace(t, src, more)
	tree, names := analyze(t, src)
	result, err := Check(context.Background(), tree, names, filepath.Join(state.Root, "nix", "a.nix"), state, NewCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range result.Findings {
		at := string(tree.Content()[tree.OffsetAt(f.Range.Start):tree.OffsetAt(f.Range.End)])
		found = append(found, strings.TrimSpace(at+" "+strings.Join(f.Fixes, " ")))
	}
	return found
}

func TestUnknown(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"in a list", `[ "TestOne" "TestTwo" "TestGone" ]`, "TestGone"},
		{"one mistake", `[ "TestOne" "TestTwo" "TestThre" ]`, "TestThre TestThree"},
		{"a mistake for a name that is there", `[ "TestOne" "TestTwo" "TestThree" "TestThre" ]`, "TestThre"},
		{"a pattern with a package", `''go test -run '^TestGone$' ./tools/a''`, "TestGone"},
		{"an attribute with the package", `f { packages = "./tools/a"; flags = "-count=1 -run '^TestGone$'"; }`, "TestGone"},
		{"the package has a name", `let p = "./tools/a"; in f { packages = p; flags = "-skip '^(TestOne|TestGone)$'"; }`, "TestGone"},
		{"below the package", `f { packages = "./tools/b/..."; flags = "-run=^TestGone$"; }`, "TestGone"},
		{"the test binary", `''x.test -test.run '^TestGone$' ./tools/a''`, "TestGone"},
		{"each alternative", `[ "-run" "^TestOne$|^TestTwo$|^TestGone$" ]`, "TestGone"},
		{"an element with the flag", `[ "-skip=^(TestOne|TestTwo|TestGone)$" ]`, "TestGone"},
		{"over two lines", "''\n  go test \\\n    -run '^TestGone$' \\\n    ./tools/a\n''", "TestGone"},
		{"with a source of its own", `f { src = lib.fileset.toSource { root = ../.; fileset = ../tools; }; tests = [ "TestOne" "TestTwo" "TestGone" ]; }`, "TestGone"},
		{"the source has a name", `{ lib }: let s = lib.cleanSource ../.; in f { src = s; tests = [ "TestOne" "TestTwo" "TestGone" ]; }`, "TestGone"},
		{"another check writes tests", `let l = [ "TestOne" "TestTwo" "TestGone" ]; checks = rec { a = f "${g { tests = l; }}"; b = f "cp x_test.go ."; }; in checks`, "TestGone"},

		{"all there", `[ "TestOne" "TestTwo" "TestThree" "FuzzB" ]`, ""},
		{"a method", `[ "TestOne" "TestTwo" "TestMethod" ]`, ""},
		{"one other", `[ "TestOne" "TestGone" ]`, ""},
		{"others of two packages", `[ "TestOne" "FuzzB" "TestGone" ]`, ""},
		{"more are missing", `[ "TestOne" "TestTwo" "TestX1" "TestX2" "TestX3" ]`, ""},
		{"other strings", `[ "TestOne" "TestTwo" "TestGone" "make" ]`, ""},
		{"a subtest", `[ "TestOne" "TestTwo" "TestGone/sub" ]`, ""},
		{"interpolation", `[ "TestOne" "TestTwo" "TestGone${x}" ]`, ""},
		{"a shard", `''go test -run '^Test[A-F]' ./tools/a''`, ""},
		{"a prefix", `''go test -run '^TestGone' ./tools/a''`, ""},
		{"no anchor in front", `''go test -run 'TestGone$' ./tools/a''`, ""},
		{"a plain name", `''go test -run TestGone ./tools/a''`, ""},
		{"a group", `''go test -run '^TestGone($|[^A-K])' ./tools/a''`, ""},
		{"a pattern for a subtest", `''go test -run '^TestGone$/^sub$' ./tools/a''`, ""},
		{"an interpolated pattern", `''go test -run '^TestGone${x}$' ./tools/a''`, ""},
		{"the pattern goes on", `''go test -run '^TestGone$'${x} ./tools/a''`, ""},
		{"no package", `''go test -run '^TestGone$' ./...''`, ""},
		{"a package that is not here", `''go test -run '^TestGone$' ./cmd''`, ""},
		{"a folder without tests", `''go test -run '^TestGone$' ./nix''`, ""},
		{"another folder", `''cd ${x} && go test -run '^TestGone$' ./tools/a''`, ""},
		{"a shell comment", "''\n  # go test -run '^TestGone$' ./tools/a\n''", ""},
		{"the package of another command", `''go vet ./tools/a; go test -run '^TestGone$' ''`, ""},
		{"a name that is no flag", `{ packages = "./tools/a"; run = "^TestGone$"; }`, ""},
		{"fetched", `let src = fetchFromGitHub { }; in [ "TestOne" "TestTwo" "TestGone" ]`, ""},
		{"an input", `{ inputs }: f { src = inputs.x; tests = [ "TestOne" "TestTwo" "TestGone" ]; }`, ""},
		{"a source from the caller", `{ src }: f { inherit src; tests = [ "TestOne" "TestTwo" "TestGone" ]; }`, ""},
		{"a folder in an input", `{ x }: f { src = "${x}/go"; tests = [ "TestOne" "TestTwo" "TestGone" ]; }`, ""},
		{"a source from the caller, elsewhere", `{ x }: let tests = [ "TestOne" "TestTwo" "TestGone" ]; in f { src = x + "/go"; inherit tests; }`, ""},
		{"generated", `f { a = "go generate ./..."; b = [ "TestOne" "TestTwo" "TestGone" ]; }`, ""},
		{"generated, in a set with a name", `let a = { tests = [ "TestOne" "TestTwo" "TestGone" ]; pre = "go generate"; }; in f a`, ""},
		{"generated around the call", `{ x = f { pre = "go generate"; } "${g { tests = [ "TestOne" "TestTwo" "TestGone" ]; }}"; }`, ""},
		{"written by the build", `f { a = "cp x tools/a/gen_test.go"; b = [ "TestOne" "TestTwo" "TestGone" ]; }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(check(t, tc.src, nil), ", "); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

const gone = `[ "TestOne" "TestTwo" "TestGone" ]`

func TestUnknownNeedsEveryFile(t *testing.T) {
	long := "package a\n//" + strings.Repeat("x", maxFile) + "\n"
	for name, more := range map[string]map[string]string{
		"a file that is too long":       {"x/long_test.go": long},
		"tests that git ignores":        {"tools/.gitignore": "*_gen_test.go\n"},
		"a submodule that is not there": {".gitmodules": "[submodule \"x\"]\n"},
	} {
		if name == "a submodule that is not there" {
			state := workspace(t, gone, more)
			if err := os.Mkdir(filepath.Join(state.Root, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			tree, names := analyze(t, gone)
			result, _ := Check(context.Background(), tree, names, filepath.Join(state.Root, "nix", "a.nix"), state, NewCache())
			if len(result.Findings) > 0 {
				t.Errorf("%s: got %v", name, result.Findings)
			}
			continue
		}
		if got := check(t, gone, more); len(got) > 0 {
			t.Errorf("%s: got %q", name, got)
		}
	}
	// The Nix file is not one of the workspace.
	state := workspace(t, gone, nil)
	tree, names := analyze(t, gone)
	result, _ := Check(context.Background(), tree, names, filepath.Join(state.Root, "node_modules", "a.nix"), state, NewCache())
	if len(result.Findings) > 0 {
		t.Errorf("an ignored Nix file: got %v", result.Findings)
	}
}

// A test in a new file counts at once, and so does one that is gone.
func TestCheckFollowsFiles(t *testing.T) {
	state := workspace(t, gone, nil)
	cache := NewCache()
	tree, names := analyze(t, gone)
	look := func(step string, want int) Result {
		t.Helper()
		result, err := Check(context.Background(), tree, names, filepath.Join(state.Root, "nix", "a.nix"), state, cache)
		if err != nil || len(result.Findings) != want || !result.Uses {
			t.Errorf("%s: got %+v, %v, want %d", step, result, err, want)
		}
		return result
	}
	result := look("at first", 1)
	for _, name := range []string{"tools/a", "tools/a/a_test.go"} {
		if _, ok := result.Stamps[filepath.Join(state.Root, filepath.FromSlash(name))]; !ok {
			t.Errorf("a change of %s goes unnoticed: %v", name, result.Stamps)
		}
	}
	write(t, state.Root, map[string]string{"tools/new/n_test.go": "package n\nfunc TestGone(t *testing.T) {}\n"})
	result = look("in a new file", 0)
	if _, ok := result.Stamps[filepath.Join(state.Root, "tools", "new", "n_test.go")]; !ok {
		t.Errorf("a change of the new file goes unnoticed: %v", result.Stamps)
	}
	write(t, state.Root, map[string]string{"tools/new/n_test.go": "package n\nfunc TestGome(t *testing.T) {}\n"})
	look("under another name", 1)
}

// The second check looks at fewer files, and still sees that a test is gone.
func TestCheckSeesRemovedTest(t *testing.T) {
	const src = `[ "TestOne" "TestTwo" "TestThree" ]`
	state := workspace(t, src, nil)
	cache := NewCache()
	tree, names := analyze(t, src)
	look := func(step string, want int) {
		t.Helper()
		result, err := Check(context.Background(), tree, names, filepath.Join(state.Root, "nix", "a.nix"), state, cache)
		if err != nil || len(result.Findings) != want || len(result.Stamps) == 0 {
			t.Errorf("%s: got %+v, %v, want %d", step, result, err, want)
		}
	}
	look("at first", 0)
	look("again", 0)
	write(t, state.Root, map[string]string{"tools/a/a_test.go": "package a\nfunc TestOne() {}\nfunc TestTwo() {}\n"})
	look("without one", 1)
	write(t, state.Root, map[string]string{"x_test.go": "package x\nfunc TestThree() {}\n"})
	look("in another file", 0)
	look("still there", 0)
	if err := os.Remove(filepath.Join(state.Root, "x_test.go")); err != nil {
		t.Fatal(err)
	}
	look("and gone", 1)
}

func TestApplies(t *testing.T) {
	for src, want := range map[string]bool{`[ "TestOne" ]`: true, `"-run ^FuzzX$"`: true, `[ "Testing" "Example" "latest" ]`: false, ``: false} {
		if got := Applies([]byte(src)); got != want {
			t.Errorf("Applies(%s) = %v", src, got)
		}
	}
}

func TestNameAt(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{`"Test▮One"`, "TestOne"}, {`"▮TestOne"`, "TestOne"}, {`"TestOne▮"`, "TestOne"},
		{`"-run '^Test▮One$'"`, "TestOne"}, {`''go test -run "^(TestOne|Test▮Two)$"''`, "TestTwo"},
		{`"Test▮One/sub case"`, "TestOne"}, {`"see Test▮One."`, "TestOne"}, {`"run Test▮One()"`, "TestOne"},
		{`"-run \"Test▮One\""`, "TestOne"}, {`"a\nTest▮One"`, "TestOne"}, {`"${x} Test▮One ${y}"`, "TestOne"},
		{`"-test.run=Fuzz▮B"`, "FuzzB"}, {`"Test▮One\nTestTwo"`, "TestOne"},
		{`"TestOne/Test▮Two"`, ""}, {`"^Test▮[A-F]"`, ""}, {`"^TestOne▮[A-F]"`, ""}, {`"Test▮One.*"`, ""}, {`"Test▮One-x"`, ""},
		{`"Test▮One${x}"`, ""}, {`"${x}Test▮One"`, ""}, {`"^Test▮One($|x)"`, ""}, {`"$Test▮One"`, ""}, {`"./Test▮One"`, ""},
		{`"Test▮One$x"`, ""}, {`"Test▮One.nix"`, ""}, {`"a ▮ TestOne"`, ""}, {`Test▮One`, ""}, {`"x" # Test▮One`, ""}, {`"${Test▮One}"`, ""},
		{`"▮"`, ""}, {``, ""},
	} {
		at := strings.Index(tc.src, mark)
		tree, _ := syntax.Parse([]byte(strings.Replace(tc.src, mark, "", 1)))
		m, ok := NameAt(tree, tree.PositionAt(max(at, 0)))
		if ok != (tc.want != "") || m.Name != tc.want {
			t.Errorf("%s: got %q, %v", tc.src, m.Name, ok)
		}
	}
}

func TestFind(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"one", `"Test▮One"`, "tools/a/a_test.go:3"},
		{"in two packages", `"Test▮Shared"`, "tools/a/a_test.go:6 tools/b/b_test.go:3"},
		{"the package is next to it", `f { packages = "./tools/b"; tests = [ "Test▮Shared" ]; }`, "tools/b/b_test.go:3"},
		{"the package is in the command", `''go test -run '^Test▮Shared$' ./tools/a''`, "tools/a/a_test.go:6"},
		{"the list has a name", `let tests = [ "Test▮Shared" ]; in f { packages = "./tools/b/..."; inherit tests; }`, "tools/b/b_test.go:3"},
		{"the list has a name and is a value", `let l = [ "Test▮Shared" ]; in f { packages = "./tools/b"; tests = l; }`, "tools/b/b_test.go:3"},
		{"for two packages", `let l = [ "Test▮Shared" ]; in [ (f { packages = "./tools/b"; tests = l; }) l ]`, "tools/a/a_test.go:6 tools/b/b_test.go:3"},
		{"the package is wrong", `f { packages = "./tools/b"; tests = [ "Test▮One" ]; }`, "tools/a/a_test.go:3"},
		{"the package is computed", `f { packages = "./${x}"; tests = [ "Test▮Shared" ]; }`, "tools/a/a_test.go:6 tools/b/b_test.go:3"},
		{"a method", `"Test▮Method"`, ""},
		{"a folder that is left out", `"Test▮Ignored"`, ""},
		{"not in a test file", `"Test▮InPlainFile"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := strings.Index(tc.src, mark)
			src := strings.Replace(tc.src, mark, "", 1)
			state := workspace(t, src, nil)
			tree, names := analyze(t, src)
			m, ok := NameAt(tree, tree.PositionAt(at))
			if !ok {
				t.Fatal("no name")
			}
			places, err := Find(context.Background(), tree, names, filepath.Join(state.Root, "nix", "a.nix"), state, NewCache(), m)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range places {
				rel, _ := state.Rel(p.Path)
				got = append(got, fmt.Sprintf("%s:%d", rel, p.Range.Start.Line+1))
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func FuzzNames(f *testing.F) {
	for _, src := range []string{gone, `"-run '^(TestA|TestB)$' ./a"`, `"-run"`, `[ "-run" "^TestA$" ]`, `"-run '"`, `''-skip=^TestA$ \''`, `"TestA\`, `let a = [ "TestA" ]; in { b = a; packages = "./x"; }`} {
		f.Add([]byte(src), 5)
	}
	f.Fuzz(func(t *testing.T, src []byte, at int) {
		tree, err := syntax.Parse(src)
		if err != nil {
			return
		}
		names := scopes.Analyze(tree)
		for _, g := range groups(tree) {
			g.packageWords(tree, names)
			foreign(tree, names, g.node)
		}
		if at >= 0 && at <= len(src) {
			if m, ok := NameAt(tree, tree.PositionAt(at)); ok && !IsName(m.Name) {
				t.Errorf("%q is no name", m.Name)
			}
		}
	})
}
