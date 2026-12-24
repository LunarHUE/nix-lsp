package server

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	goPackage = "{ buildGoModule }:\nbuildGoModule rec {\n  pname = \"app\";\n  version = \"1\";\n  src = ./.;\n  vendorHash = \"" + oldHash + "\";\n}\n"
	goTitle   = "Update vendorHash (downloads the dependencies)"
	depsDrv   = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-app-go-modules.drv"
)

// startBuild opens a package that the fake nix finds and gives newHash.
func startBuild(t *testing.T, settings map[string]any) (*evalClient, *editor) {
	t.Helper()
	c := newEvalClient(t, map[string]string{"package.nix": goPackage})
	c.answer("names.json", `["app"]`)
	c.answer("size.json", "0")
	c.answer("match.json", `[{"index":0,"files":["`+fakeStore+`/package.nix"]}]`)
	c.answer("fix.json", `{"hash":"`+oldHash+`","drv":"`+depsDrv+`"}`)
	c.answer("build.err", "error: hash mismatch in fixed-output derivation '"+depsDrv+"':\n  specified: "+oldHash+"\n  got: "+newHash+"\n")
	c.start(settings)
	e := &editor{}
	c.handler.SetCaller(e)
	c.handler.SetNotifier(e)
	c.handler.nix.mu.Lock()
	c.handler.nix.applyEdit, c.handler.nix.versionedEdits, c.handler.nix.progress = true, true, true
	c.handler.nix.mu.Unlock()
	c.open(goPackage)
	return c, e
}

func (c *evalClient) open(text string) {
	c.t.Helper()
	if _, err := c.handler.Handle(c.t.Context(), lsp.MethodTextDocumentDidOpen, mustJSON(c.t, map[string]any{
		"textDocument": map[string]any{"uri": c.uri("package.nix"), "text": text, "version": 1},
	})); err != nil {
		c.t.Fatal(err)
	}
}

func (c *evalClient) hashActions() []CodeAction {
	c.t.Helper()
	line, character := posOf(c.t, goPackage, "sha256-", 0)
	return slices.DeleteFunc(requestCodeActions(c.t, c.handler, c.uri("package.nix"), line, character, line, character, nil),
		func(a CodeAction) bool { return a.Title != goTitle })
}

func (c *evalClient) clickHash() {
	c.t.Helper()
	eventually(c.t, "the offer", func() bool { return len(c.hashActions()) == 1 })
	if _, err := c.handler.Handle(c.t.Context(), lsp.MethodWorkspaceExecuteCommand, mustJSON(c.t, c.hashActions()[0].Command)); err != nil {
		c.t.Fatal(err)
	}
}

func (e *editor) saw() (messages string, edits int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.messages, "\n"), len(e.edits)
}

func TestBuildHashAction(t *testing.T) {
	c, e := startBuild(t, evalOn)
	eventually(t, "the offer", func() bool { return len(c.hashActions()) == 1 })
	if ran := append(c.log("run build"), c.log("ask names")...); len(ran) != 0 {
		t.Errorf("offering ran %q", ran)
	}
	c.clickHash()
	messages, edits := e.saw()
	if messages != "" || edits != 1 {
		t.Fatalf("%d edits, messages %q", edits, messages)
	}
	if got := e.edits[0].Edit.DocumentChanges[0].Edits[0].NewText; got != `"`+newHash+`"` {
		t.Errorf("wrote %s", got)
	}
}

func TestBuildHashNeedsEvaluation(t *testing.T) {
	for name, settings := range map[string]map[string]any{
		"off":         {"enable": false, "workspaceTrusted": true},
		"not trusted": {"enable": true, "workspaceTrusted": false},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := startBuild(t, settings)
			if got := c.hashActions(); len(got) != 0 {
				t.Errorf("offered %q", actionTitles(got))
			}
			if ran := c.log(""); len(ran) != 0 {
				t.Errorf("ran %q", ran)
			}
		})
	}
}

func TestBuildHashRefusals(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(*testing.T, *evalClient)
		want    string
	}{
		"unsaved": {func(_ *testing.T, c *evalClient) { writeFile(t, filepath.Join(c.root, "package.nix"), "{ }") }, "Save package.nix first"},
		"untracked": {func(t *testing.T, c *evalClient) {
			runGit(t, c.root, "init", "-q")
			runGit(t, c.root, "add", "flake.nix")
		}, `git does not track package.nix, so Nix cannot see it. Run "git add" for it first`},
		"already right": {func(_ *testing.T, c *evalClient) {
			c.answer("build.err", "error: hash mismatch in fixed-output derivation '"+depsDrv+"':\n  specified: "+oldHash+"\n  got: "+oldHash+"\n")
		}, "The hash in package.nix is already right."},
		"no package": {func(_ *testing.T, c *evalClient) { c.answer("match.json", "[]") }, "no package of this flake uses this vendorHash"},
	} {
		t.Run(name, func(t *testing.T) {
			c, e := startBuild(t, evalOn)
			test.prepare(t, c)
			c.clickHash()
			e.message(t, test.want)
			if messages, edits := e.saw(); edits != 0 {
				t.Errorf("%d edits, messages %q", edits, messages)
			}
		})
	}
}

// Turning evaluation off takes back the consent, so a running build ends.
func TestEvaluationOffStopsBuild(t *testing.T) {
	c, e := startBuild(t, evalOn)
	c.answer("build.wait", "x")
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.clickHash()
	}()
	eventually(t, "the build", func() bool { return len(c.log("run build")) == 1 })
	c.handler.configureEval(evalSettings{})
	<-done
	e.message(t, "evaluation was turned off")
	if messages, edits := e.saw(); edits != 0 {
		t.Errorf("%d edits, messages %q", edits, messages)
	}
	if got := c.hashActions(); len(got) != 0 {
		t.Errorf("still offered %q", actionTitles(got))
	}
}

func TestHashQuery(t *testing.T) {
	// hashQuery takes the real path, and a temporary folder can be a short name or a link.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	flake := `{ outputs = { nixpkgs, ... }: let system = "` + eval.System() + `"; in {
  packages.` + eval.System() + ` = {
    other = nixpkgs.a ./other.nix;
    mine = nixpkgs.legacyPackages.${system}.callPackage ./dir { };
  };
}; }`
	writeFile(t, filepath.Join(root, "flake.nix"), flake)
	source := "{ lib, version, src }: f {\n  /* é */ \"pname\" = \"a\\\"b\"; inherit version;\n  inherit (src) rev;\n  meta.x = 1; ${lib.x} = 2;\n  npmDepsHash = lib.fakeHash;\n}\n"
	path := filepath.Join(root, "dir", "default.nix")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, source)
	line, character := posOf(t, source, "lib.fakeHash", 0)
	tree, err := syntax.Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	field, ok := fetchers.BuildHashAt(tree, syntax.Position{Line: line, Character: character})
	if !ok {
		t.Fatal("no hash")
	}
	q, err := hashQuery(root, path, []byte(source), field)
	if err != nil {
		t.Fatal(err)
	}
	// The é has two bytes, and Nix counts those.
	want := []eval.Mark{{Name: "pname", Line: 2, Column: 12}, {Name: "version", Line: 2, Column: 38}, {Name: "rev", Line: 3, Column: 17}, {Name: "npmDepsHash", Line: 5, Column: 3}}
	if !slices.Equal(q.Marks, want) {
		t.Errorf("marks %+v, want %+v", q.Marks, want)
	}
	if q.Known || !q.Single || !slices.Contains(q.Likely, `a"b`) || !slices.Contains(q.Likely, "mine") || slices.Contains(q.Likely, "other") {
		t.Errorf("got %+v", q)
	}
}
