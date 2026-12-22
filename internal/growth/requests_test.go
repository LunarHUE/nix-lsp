package growth

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// counting reports whether steps are counted. If not, it runs the calling test
// again in a process where they are, as TestGrowth does.
func counting(t *testing.T, flags ...string) bool {
	t.Helper()
	if steps != nil {
		return true
	}
	overlay, err := writeOverlay(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"test", "-vet=off", "-count=1", "-v", "-overlay", overlay, "-run", "^" + t.Name() + "$"}, flags...)
	out, err := exec.Command("go", append(args, ".")...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
	return false
}

// notifications are the messages about a document that make the server compute it
// again, in the order they are sent. The wait for the diagnostics is part of each,
// so their work counts too.
var notifications = []struct {
	name, method string
	params       func(in *input, document map[string]any) map[string]any
}{
	{"open", lsp.MethodTextDocumentDidOpen, func(in *input, document map[string]any) map[string]any {
		document["text"] = string(in.source) + "\n"
		return map[string]any{"textDocument": document}
	}},
	{"change", lsp.MethodTextDocumentDidChange, func(in *input, document map[string]any) map[string]any {
		return map[string]any{"textDocument": document, "contentChanges": []any{map[string]any{
			"range": map[string]any{"start": at(in.middle), "end": at(in.middle)}, "text": "z",
		}}}
	}},
	{"close", lsp.MethodTextDocumentDidClose, func(_ *input, document map[string]any) map[string]any {
		return map[string]any{"textDocument": document}
	}},
}

func at(p syntax.Position) map[string]int {
	return map[string]int{"line": p.Line, "character": p.Character}
}

func (in *input) uri(t *testing.T) string {
	t.Helper()
	uri, err := vfs.PathToURI(in.path)
	if err != nil {
		t.Fatal(err)
	}
	return uri
}

// send sends one message and waits until the server is done with it.
func (in *input) send(t *testing.T, method string, params any) any {
	t.Helper()
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := in.handler.Handle(context.Background(), method, data)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	if err := in.handler.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	return answer
}

// TestGrowthOfMessages covers the messages that TestGrowth has no stage for. It
// runs in bubbles, whose fake clock makes the wait after an edit free.
func TestGrowthOfMessages(t *testing.T) {
	if !counting(t) {
		return
	}
	// The parsers are shared, so no bubble may make them.
	if _, err := syntax.Parse(nil); err != nil {
		t.Fatal(err)
	}
	check := func(name string, small, large int64) {
		if ratio := float64(large) / float64(max(small, fewSteps)); ratio > maxRatio {
			t.Errorf("%s: %d steps became %d at twice the size, ratio %.1f", name, small, large, ratio)
		}
	}
	for _, shape := range sortedKeys(shapes) {
		run := func(n int) (counts []int64) {
			synctest.Test(t, func(t *testing.T) {
				in := newInput(t, shapes[shape](n))
				for i, message := range notifications {
					params := message.params(in, map[string]any{"uri": in.uri(t), "version": i + 2})
					before := steps.Load()
					in.send(t, message.method, params)
					counts = append(counts, steps.Load()-before)
				}
			})
			return counts
		}
		small, large := run(size/2), run(size) // half of what TestGrowth takes, to save time
		for i, message := range notifications {
			check(shape+": "+message.name, small[i], large[i])
		}
	}
	for name, message := range map[string]struct {
		method string
		params any
	}{
		// Nothing matches, so no cap ends the search early.
		"symbol search": {lsp.MethodWorkspaceSymbol, map[string]any{"query": "nosuchname"}},
		"settings": {lsp.MethodWorkspaceDidChangeConfiguration, map[string]any{
			"settings": map[string]any{"nixls": map[string]any{"nixVersion": "2.18"}},
		}},
	} {
		run := func(files int) (count int64) {
			synctest.Test(t, func(t *testing.T) {
				in := &input{handler: openWorkspace(t, workspace(t, files))}
				defer in.handler.Close()
				before := steps.Load()
				in.send(t, message.method, message.params)
				count = steps.Load() - before
			})
			return count
		}
		small, large := run(size/2), run(size)
		if small < size/2 {
			t.Errorf("workspace: %s took %d steps for %d files, so it did not look at them", name, small, size/2)
		}
		check("workspace: "+name, small, large)
	}
	run := func(n int) (count int64) {
		synctest.Test(t, func(t *testing.T) {
			in := newInput(t, shapes["lib"](n))
			answer, err := in.ask(lsp.MethodTextDocumentCompletion, "lib.")
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(answer)
			var list struct{ Items []any }
			if err := json.Unmarshal(data, &list); err != nil || len(list.Items) == 0 {
				t.Fatalf("no completions to resolve: %s, %v", data, err)
			}
			before := steps.Load()
			for _, item := range list.Items[:min(10, len(list.Items))] {
				in.send(t, lsp.MethodCompletionItemResolve, item)
			}
			count = steps.Load() - before
		})
		return count
	}
	check("completion details", run(size), run(2*size))
}

// uncounted lists the methods without a stage, with the reason.
var uncounted = map[string]string{
	"MethodInitialize":                     "the stage workspace: index sends it",
	"MethodTextDocumentFormatting":         "it runs a program; the stage formatter edits covers the rest",
	"MethodWorkspaceExecuteCommand":        "it runs programs; finding the hash or input is part of the code actions",
	"MethodWindowWorkDoneProgressCancel":   "it reads no file",
	"MethodTextDocumentDidSave":            "it only sets a timer",
	"MethodWorkspaceDidChangeWatchedFiles": "the workspace edits of TestGrowth send it",
}

// TestEveryMethodHasAStage reads the methods the server handles from its source,
// so that a new one needs a stage or a reason.
func TestEveryMethodHasAStage(t *testing.T) {
	handled := methodsIn(t, filepath.Join("..", "server", "handler.go"), "handledMethods")
	if len(handled) < 20 {
		t.Fatalf("handler.go lists only %v", handled)
	}
	tests, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	counted := map[string]bool{}
	for _, name := range tests {
		if name == "mutation_test.go" {
			continue // it bounds the work and does not compare two sizes
		}
		for method := range methodsIn(t, name, "") {
			counted[method] = true
		}
	}
	for _, method := range sortedKeys(handled) {
		if uncounted[method] == "" && !counted[method] {
			t.Errorf("lsp.%s has no growth stage; add one, or a reason to uncounted", method)
		}
		delete(uncounted, method)
	}
	for method := range uncounted {
		t.Errorf("lsp.%s has a reason but the server does not handle it", method)
	}
}

// methodsIn returns the names X of every lsp.MethodX in the Go file at path, or
// only of those in the variable called within.
func methodsIn(t *testing.T, path, within string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	collect := func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "lsp" && len(selector.Sel.Name) > 6 && selector.Sel.Name[:6] == "Method" {
				found[selector.Sel.Name] = true
			}
		}
		return true
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if within == "" {
			return collect(node)
		}
		if spec, ok := node.(*ast.ValueSpec); ok && spec.Names[0].Name == within {
			ast.Inspect(spec, collect)
		}
		return true
	})
	return found
}

// Requests about a selection, which the stages in growth_test.go do not make.
func init() {
	stages["request/actions of a selection"] = func(in *input) {
		uri, err := vfs.PathToURI(in.path)
		if err != nil {
			panic(err)
		}
		whole := in.tree.Root().Range()
		params, _ := json.Marshal(map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"range":        map[string]any{"start": at(whole.Start), "end": at(whole.End)},
		})
		in.handler.Handle(context.Background(), lsp.MethodTextDocumentCodeAction, params)
	}
}
