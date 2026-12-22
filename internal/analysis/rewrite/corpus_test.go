package rewrite

import (
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	corpusFiles   = 2500
	corpusMaxSize = 64 << 10 // every place in a file costs a parse of it
)

// corpusNix says how many rewrites of a common kind there are for each one that
// nix-instantiate compares. It compares all of the other kinds.
var corpusNix = map[string]int{"ReplaceWith": 5, "Nest": 12, "Flatten": 4}

// all has every name in every environment.
type all struct{}

func (all) Has(syntax.Node, string) Answer { return Yes }

// TestCorpus tries every rewrite at every place in files spread over the .nix files
// under NIXLS_CORPUS. Each result must parse, and its names must mean what they did.
// Where nix-instantiate exists, it must read the same program from a sample.
func TestCorpus(t *testing.T) {
	root := os.Getenv("NIXLS_CORPUS")
	if root == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	var files []string
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || filepath.Ext(path) != ".nix" {
			return nil
		}
		files = append(files, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := &corpus{t: t, state: t.TempDir(), count: map[string]int{}}
	if _, err := exec.LookPath("nix-instantiate"); err != nil {
		t.Log("no nix-instantiate to compare with")
	} else {
		c.samples = make(chan sample, 100)
	}
	paths := make(chan string)
	var readers, nixes sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for path := range paths {
				c.file(path)
			}
		})
		if c.samples != nil {
			nixes.Go(func() {
				for s := range c.samples {
					c.compare(s)
				}
			})
		}
	}
	for i := 0; i < len(files); i += max(1, len(files)/corpusFiles) {
		paths <- files[i]
	}
	close(paths)
	readers.Wait()
	if c.samples != nil {
		close(c.samples)
	}
	nixes.Wait()
	for _, what := range slices.Sorted(maps.Keys(c.count)) {
		t.Logf("%6d %s", c.count[what], what)
	}
}

type corpus struct {
	t       *testing.T
	state   string      // for nix-instantiate
	samples chan sample // nil without nix-instantiate

	mu    sync.Mutex
	count map[string]int
}

// sample is one rewrite for nix-instantiate to read.
type sample struct {
	path, kind string
	src, out   []byte
	rewrite    Rewrite
}

func (c *corpus) add(what string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count[what]++
	return c.count[what]
}

func (c *corpus) file(path string) {
	src, err := os.ReadFile(path)
	if err != nil {
		c.add("files unreadable")
		return
	}
	if len(src) > corpusMaxSize {
		c.add("files too large")
		return
	}
	tree, err := syntax.Parse(src)
	if err != nil || tree.Root().HasError() {
		c.add("files with syntax errors")
		return
	}
	c.add("files checked")
	file := scopes.Analyze(tree)
	before := meanings(tree, file, all{})

	try := func(kind string, n syntax.Node, names Names, rewrite func(at syntax.Position) (Rewrite, bool)) {
		r, ok := rewrite(n.Range().Start)
		if !ok {
			c.add(kind + ": refused")
			return
		}
		nth := c.add(kind + ": offered")
		was := before
		if names != (all{}) {
			was = meanings(tree, file, names)
		}
		out, applied := edit.Apply(src, r.Edits)
		after, err := syntax.Parse(out)
		if !applied || err != nil || after.Root().HasError() {
			c.t.Errorf("%s:%d: %s: does not parse", path, n.Range().Start.Line+1, kind)
			return
		}
		afterFile := scopes.Analyze(after)
		if k, ok := names.(Known); ok {
			k.File = afterFile
			names = k
		}
		if now := meanings(after, afterFile, names); !sameMeaning(r, was, now) {
			c.t.Errorf("%s:%d: %s: names changed meaning", path, n.Range().Start.Line+1, kind)
		}
		if c.samples != nil && nth%max(1, corpusNix[kind]) == 0 {
			c.samples <- sample{path, kind, src, out, r}
		}
	}
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "with_expression":
			try("ReplaceWith", n, all{}, func(at syntax.Position) (Rewrite, bool) { return ReplaceWith(tree, file, at, all{}) })
			known := Known{File: file}
			try("ReplaceWith, known names", n, known, func(at syntax.Position) (Rewrite, bool) { return ReplaceWith(tree, file, at, known) })
		case "list_expression":
			try("UseWith", n, all{}, func(at syntax.Position) (Rewrite, bool) { return UseWith(tree, file, at) })
		case "binding", "inherit_from":
			try("Inherit", n, all{}, func(at syntax.Position) (Rewrite, bool) { return Inherit(tree, at) })
			if n.Kind() == "binding" {
				try("Nest", n, all{}, func(at syntax.Position) (Rewrite, bool) { return Nest(tree, at) })
				try("Flatten", n, all{}, func(at syntax.Position) (Rewrite, bool) { return Flatten(tree, at) })
			}
		}
		return true
	})
}

// compare has Nix print both programs. Nest and Flatten must not change a byte. The
// others may change only the tokens that the edits remove or add, and brackets.
func (c *corpus) compare(s sample) {
	want, ok := nix(c.t, c.state, string(s.src), "--parse")
	if !ok {
		c.add("nix: rejects the original")
		return
	}
	got, ok := nix(c.t, c.state, string(s.out), "--parse")
	if !ok {
		c.t.Errorf("%s: %s: nix rejects the result: %s", s.path, s.kind, got)
		return
	}
	if s.kind != "Nest" && s.kind != "Flatten" {
		drop := map[string]bool{"(": true, ")": true, ".": true, ";": true, "=": true, "inherit": true, "with": true}
		for _, e := range s.rewrite.Edits {
			for _, text := range []string{string(s.src[e.Start:e.End]), e.Text} {
				for _, t := range syntax.Lex([]byte(text)) {
					drop[text[t.Start:t.End]] = true
				}
			}
		}
		if s.rewrite.Title == "Remove unused with" {
			drop["/"] = true
		}
		want, got = tokensWithout(want, drop), tokensWithout(got, drop)
	}
	if got != want {
		c.t.Errorf("%s: %s: nix reads another program", s.path, s.kind)
		return
	}
	c.add("nix: agrees on " + s.kind)
}

// tokensWithout returns the sorted tokens that are not in drop. With "/" in it, paths
// go too, because Nix prints them in full.
func tokensWithout(src string, drop map[string]bool) string {
	var kept []string
	for _, t := range syntax.Lex([]byte(src)) {
		if text := src[t.Start:t.End]; !drop[text] && !(drop["/"] && t.Kind == syntax.TokenPath) {
			kept = append(kept, text)
		}
	}
	slices.Sort(kept)
	return strings.Join(kept, " ")
}
