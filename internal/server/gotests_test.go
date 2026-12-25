package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

const unknownGoTest = "unknown-go-test"

// goTestFiles are two packages with tests, and src as nix/a.nix.
func goTestFiles(src string) map[string]string {
	return map[string]string{
		"flake.nix":         "{ outputs = _: { }; }",
		"nix/a.nix":         src,
		"tools/a/a_test.go": "package a\n\n// TestOne tests one.\nfunc TestOne(t *testing.T) {\n}\n\nfunc TestTwo(t *testing.T) {}\nfunc TestThree(t *testing.T) {}\nfunc TestShared(t *testing.T) {}\n",
		"tools/b/b_test.go": "package b\n\nfunc TestShared(t *testing.T) { b() }\n",
	}
}

func unknownTests(t *testing.T, h *Handler, uri string) (found []protocolDiagnostic) {
	t.Helper()
	for _, d := range settled(t, h, uri) {
		if d.Code == unknownGoTest {
			found = append(found, d)
		}
	}
	return found
}

func TestGoTestHoverAndDefinition(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		hover     []string
		places    string
	}{
		{"in a list", `[ "Test▮One" ]`, []string{"```go\n// TestOne tests one.\nfunc TestOne(t *testing.T)\n```", "[tools/a/a\\_test.go:4]("}, "tools/a/a_test.go:4"},
		{"a value", `{ run = "Test▮One"; }`, []string{"func TestOne("}, "tools/a/a_test.go:4"},
		{"in a pattern", `''go test -run '^(TestOne|Test▮Two)$' ./tools/a''`, []string{"func TestTwo("}, "tools/a/a_test.go:7"},
		{"a subtest", `"Test▮One/sub case"`, []string{"func TestOne("}, "tools/a/a_test.go:4"},
		{"in two packages", `[ "Test▮Shared" ]`, []string{"tools/a/a", "tools/b/b"}, "tools/a/a_test.go:9 tools/b/b_test.go:3"},
		{"in one of them", `f { packages = "./tools/b"; tests = [ "Test▮Shared" ]; }`, []string{"tools/b/b"}, "tools/b/b_test.go:3"},
		{"a shard", `"-run '^Test▮[A-F]'"`, nil, ""},
		{"no test", `[ "Test▮Gone" ]`, nil, ""},
		{"a variable", `Test▮One: 1`, nil, "nix/a.nix:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPassedTester(t, goTestFiles(strings.Replace(tc.src, cursorMark, "", 1)))
			got := p.hover("nix/a.nix", tc.src)
			for _, want := range tc.hover {
				if !strings.Contains(got, want) {
					t.Errorf("hover is %q, want %q", got, want)
				}
			}
			if strings.Contains(got, "func Test") != (tc.hover != nil) {
				t.Errorf("hover is %q", got)
			}
			pos := p.find("nix/a.nix", tc.src)
			result, err := p.handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, mustJSON(t, map[string]any{
				"textDocument": map[string]any{"uri": p.uri("nix/a.nix")}, "position": pos,
			}))
			if err != nil {
				t.Fatal(err)
			}
			var places []string
			add := func(l Location) {
				places = append(places, fmt.Sprintf("%s:%d", strings.TrimPrefix(l.URI, p.uri("")+"/"), l.Range.Start.Line+1))
			}
			switch result := result.(type) {
			case *Location:
				add(*result)
			case []Location:
				for _, l := range result {
					add(l)
				}
			}
			if got := strings.Join(places, " "); got != tc.places {
				t.Errorf("definition is %q, want %q", got, tc.places)
			}
		})
	}
}

func TestUnknownGoTest(t *testing.T) {
	const src = `[ "TestOne" "TestTwo" "TestThre" ]`
	p := newPassedTester(t, goTestFiles(src))
	p.open("nix/a.nix")
	uri := p.uri("nix/a.nix")
	found := unknownTests(t, p.handler, uri)
	if len(found) != 1 || !strings.Contains(found[0].Message, "`TestThre`. Did you mean `TestThree`?") {
		t.Fatalf("got %+v", found)
	}
	if got := titles(actionsFor(t, p.handler, uri, found[0])); !slices.Contains(got, "Change to 'TestThree' (quickfix)") || !slices.Contains(got, "Ignore unknown-go-test here (quickfix)") {
		t.Errorf("actions are %q", got)
	}
	action := actionByTitle(t, actionsFor(t, p.handler, uri, found[0]), "Change to 'TestThree'")
	if got := applyEdits(t, src, editsFor(t, action, uri)); got != strings.Replace(src, "TestThre", "TestThree", 1) {
		t.Errorf("the fix gives %s", got)
	}
	p.edit("nix/a.nix", "# nixls: ignore unknown-go-test\n"+src)
	if found := unknownTests(t, p.handler, uri); len(found) > 0 {
		t.Errorf("the comment does not silence %+v", found)
	}
}

// The warning follows Go files, which no Nix file shows: at once if the editor reports
// the change or saves a file, and else for the packages of the other tests.
func TestUnknownGoTestFollowsFiles(t *testing.T) {
	for _, open := range []bool{true, false} {
		p := newPassedTester(t, goTestFiles(`[ "TestOne" "TestTwo" "TestGone" ]`))
		if open {
			p.open("nix/a.nix")
		}
		uri := p.uri("nix/a.nix")
		look := func(step string, want int) {
			t.Helper()
			p.wait()
			if found := unknownTests(t, p.handler, uri); len(found) != want {
				t.Errorf("open %v, %s: got %+v, want %d", open, step, found, want)
			}
		}
		const with = "package x\nfunc TestGone(t *testing.T) {}\n"
		look("at first", 1)
		p.write("tools/new/n_test.go", with, 1)
		look("reported in a new package", 0)
		if err := os.RemoveAll(filepath.Join(p.root, "tools", "new")); err != nil {
			t.Fatal(err)
		}
		p.handler.keeper.CheckFiles()
		look("gone, and nobody reports it", 1)
		writeFile(t, filepath.Join(p.root, "tools", "a", "more_test.go"), with)
		p.handler.keeper.CheckFiles()
		look("in a new file next to the others, and nobody reports it", 0)
		writeFile(t, filepath.Join(p.root, "tools", "a", "more_test.go"), "package x\n")
		p.handler.keeper.CheckFiles()
		look("removed from the file", 1)
		writeFile(t, filepath.Join(p.root, "elsewhere_test.go"), with)
		if _, err := p.handler.Handle(context.Background(), lsp.MethodTextDocumentDidSave, mustJSON(t, map[string]any{
			"textDocument": map[string]any{"uri": uri},
		})); err != nil {
			t.Fatal(err)
		}
		look("elsewhere, after a save", 0)
	}
}

// A saved result does not say which Go files it is for.
func TestUnknownGoTestIsNotKept(t *testing.T) {
	root := t.TempDir()
	for name, text := range goTestFiles(`[ "TestOne" "TestTwo" "TestGone" ]`) {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	dir, uri := t.TempDir(), mustURI(t, filepath.Join(root, "nix", "a.nix"))
	for i, more := range []string{"func TestGone() {}", "", "func TestGone() {}"} {
		writeFile(t, filepath.Join(root, "x_test.go"), "package x\n"+more+"\n")
		found, _ := firstPass(t, dir, root, map[string]any{"optionsPath": "off", "packagesPath": "off"})
		if got, want := len(found[uri]) == 1, more == ""; got != want {
			t.Errorf("start %d shows %+v, want the warning: %v", i, found[uri], want)
		}
	}
}

func TestUnknownGoTestLeavesOutIgnored(t *testing.T) {
	root := t.TempDir()
	files := goTestFiles(`[ "TestOne" "TestTwo" "TestGone" ]`)
	files[".gitignore"] = "/gen/\n"
	files["gen/g_test.go"] = "package g\nfunc TestGone() {}\n"
	files["gen/a.nix"] = files["nix/a.nix"]
	for name, text := range files {
		writeFile(t, filepath.Join(root, filepath.FromSlash(name)), text)
	}
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	h := newTestHandler()
	t.Cleanup(h.Close)
	initWorkspace(t, h, root)
	if found := unknownTests(t, h, mustURI(t, filepath.Join(root, "nix", "a.nix"))); len(found) != 0 {
		t.Errorf("a test in an ignored folder: got %+v", found)
	}
	uri := mustURI(t, filepath.Join(root, "gen", "a.nix"))
	openDocument(t, h, uri, files["gen/a.nix"])
	if found := unknownTests(t, h, uri); len(found) != 0 {
		t.Errorf("an ignored Nix file: got %+v", found)
	}
}
