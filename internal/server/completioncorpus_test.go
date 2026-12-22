package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// nameUse is a name that somebody wrote, with only its first letters left.
type nameUse struct {
	group, name string
	file        string
	src         string
	pos         syntax.Position
}

const (
	// usesPerFile keeps one long file from deciding the rates.
	usesPerFile = 4
	usesPerRun  = 1200
	usesShown   = 100
)

// TestCompletionCorpus takes names that people wrote under `with lib;` and options
// in modules inside a flake.nix, cuts each down to two letters and asks for
// completion there. It logs how often the name is offered and at what rank.
// NIXLS_CORPUS names the corpus directory. With -v it also shows some answers.
func TestCompletionCorpus(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the completion check")
	}
	var pins corpusPins
	readCorpusJSON(t, "pins.json", &pins)
	var data [2]string
	for name := range pins.Data {
		packed, err := os.Open(filepath.Join(corpus, "data", name))
		if err != nil {
			t.Fatal(err)
		}
		defer packed.Close()
		path := filepath.Join(t.TempDir(), "data.json")
		plain, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(plain, brotli.NewReader(packed)); err != nil {
			t.Fatal(err)
		}
		plain.Close()
		if strings.Contains(name, "options") {
			data[0] = path
		} else {
			data[1] = path
		}
	}
	probe := newTestHandler()
	defer probe.Close()
	initWithDatasets(t, probe, t.TempDir(), data[0], data[1])
	for deadline := time.Now().Add(time.Minute); probe.options.Snapshot() == nil || probe.packages.Snapshot() == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the datasets did not load")
		}
	}
	index := probe.options.Snapshot().Index

	var paths []string
	err := filepath.WalkDir(filepath.Join(corpus, "repos"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(filepath.Join(corpus, "repos"), path)
		rel = filepath.ToSlash(rel)
		every := uint32(1)
		for prefix, n := range pins.Sample {
			if strings.HasPrefix(rel, prefix) {
				every = uint32(n)
			}
		}
		if entry.Type().IsRegular() && strings.HasSuffix(path, ".nix") && order(rel)%every == 0 {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	groups := map[string][]nameUse{}
	inParallel(paths, func(path string) {
		source, err := os.ReadFile(path)
		if err != nil || len(source) > 200_000 {
			return
		}
		rel, _ := filepath.Rel(filepath.Join(corpus, "repos"), path)
		uses := nameUses(filepath.ToSlash(rel), string(source), index)
		mu.Lock()
		defer mu.Unlock()
		for _, use := range uses {
			groups[use.group] = append(groups[use.group], use)
		}
	})

	for _, group := range []string{"with", "option", "option, open"} {
		uses := groups[group]
		slices.SortFunc(uses, func(a, b nameUse) int {
			return cmp.Or(cmp.Compare(order(a.file+a.name), order(b.file+b.name)), cmp.Compare(a.file, b.file), cmp.Compare(a.pos.Line, b.pos.Line))
		})
		found := len(uses)
		uses = uses[:min(found, usesPerRun)]
		offered, top1, top5, top10, total := 0, 0, 0, 0, 0
		var took []time.Duration
		missed := map[string]int{}
		for i, use := range uses {
			// A flake.nix below the root is an ordinary file to the server.
			uri := mustURI(t, filepath.Join(t.TempDir(), "flake.nix"))
			openDocument(t, probe, uri, use.src)
			start := time.Now()
			items := labelsByRank(t, probe, uri, use.pos)
			took = append(took, time.Since(start))
			if _, err := probe.Handle(context.Background(), "textDocument/didClose", mustJSON(t, map[string]any{"textDocument": map[string]any{"uri": uri}})); err != nil {
				t.Fatal(err)
			}
			rank := slices.Index(items, use.name) + 1
			if rank > 0 {
				offered++
				total += rank
			} else {
				missed[fmt.Sprintf("%s %s:%d", use.name, use.file, use.pos.Line+1)]++
			}
			for limit, count := range map[int]*int{1: &top1, 5: &top5, 10: &top10} {
				if rank > 0 && rank <= limit {
					*count++
				}
			}
			if i < usesShown {
				t.Logf("%s: %s:%d %s rank %d of %d: %s", group, use.file, use.pos.Line+1, use.name, rank, len(items), strings.Join(items[:min(len(items), 12)], " "))
			}
		}
		if len(uses) == 0 {
			t.Errorf("%s: the corpus has no such name", group)
			continue
		}
		slices.Sort(took)
		percent := func(n int) string { return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(len(uses))) }
		t.Logf("RATE %-13s %5d found, %4d asked: offered %s, first %s, top 5 %s, top 10 %s, mean rank %.1f, median time %v",
			group, found, len(uses), percent(offered), percent(top1), percent(top5), percent(top10),
			float64(total)/float64(max(offered, 1)), took[len(took)/2].Round(10*time.Microsecond))
		t.Logf("%s: not offered: %v", group, missed)
	}
}

// order gives the same shuffled order on every run.
func order(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s))
	return h.Sum32()
}

// labelsByRank returns the labels in the order an editor shows them.
func labelsByRank(t *testing.T, handler *Handler, uri string, pos syntax.Position) []string {
	t.Helper()
	answer, err := handler.Handle(context.Background(), "textDocument/completion", positionParams(t, uri, pos.Line, pos.Character))
	if err != nil {
		t.Fatal(err)
	}
	// Some answers are a list and some a bare array.
	var list CompletionList
	if text := mustJSON(t, answer); json.Unmarshal(text, &list) != nil {
		json.Unmarshal(text, &list.Items)
	}
	slices.SortStableFunc(list.Items, func(a, b CompletionItem) int {
		return cmp.Or(cmp.Compare(cmp.Or(a.SortText, a.Label), cmp.Or(b.SortText, b.Label)), cmp.Compare(a.Label, b.Label))
	})
	labels := make([]string, len(list.Items))
	for i, item := range list.Items {
		labels[i] = item.Label
	}
	return labels
}

var (
	libEnv       = regexp.MustCompile(`^(?:pkgs\.)?lib((?:\.[A-Za-z]+)*)$`)
	flakeModules = regexp.MustCompile(`(nixosSystem|darwinSystem|homeManagerConfiguration)$`)
)

// nameUses finds the names to ask for in one file. It reads the tree on its own,
// so that a mistake in the completion code does not hide itself.
func nameUses(file, src string, index *options.Index) []nameUse {
	tree, err := syntax.Parse([]byte(src))
	if err != nil || tree.Root().HasError() {
		return nil
	}
	var uses []nameUse
	cut := func(group, name string, node syntax.Node, until syntax.Position) {
		start := tree.OffsetAt(node.Range().Start)
		at := start + 2
		cutSrc := src[:at] + src[tree.OffsetAt(until):]
		uses = append(uses, nameUse{group, name, file, cutSrc, tree.PositionAt(at)})
	}

	analysis := scopes.Analyze(tree)
	seen := map[string]bool{}
	tree.Walk(func(node syntax.Node) bool {
		switch node.Kind() {
		case "variable_expression":
			name := node.Text()
			ref := analysis.ReferenceAt(node.Range().Start)
			if len(name) < 3 || seen[name] || ref == nil || ref.Target != nil || !underWith(node, name) {
				return true
			}
			seen[name] = true
			cut("with", name, node, node.Range().End)
		case "apply_expression":
			function, argument, ok := syntax.Application(node)
			if !ok || !flakeModules.MatchString(function.Text()) {
				return true
			}
			inlineOptions(argument, index, func(segment, binding syntax.Node, name string) {
				cut("option", name, segment, segment.Range().End)
				cut("option, open", name, segment, binding.Range().End)
			})
		}
		return true
	})
	perGroup := map[string]int{}
	slices.SortStableFunc(uses, func(a, b nameUse) int { return cmp.Compare(order(a.name), order(b.name)) })
	return slices.DeleteFunc(uses, func(use nameUse) bool {
		perGroup[use.group]++
		return perGroup[use.group] > usesPerFile
	})
}

// underWith reports whether the first `with` around node that is spelled as a part
// of lib or as builtins has the name.
func underWith(node syntax.Node, name string) bool {
	for at := node.Parent(); !at.IsZero(); at = at.Parent() {
		if at.Kind() != "with_expression" {
			continue
		}
		env := at.ChildByFieldName("environment")
		if env.Range().Start == node.Range().Start {
			continue
		}
		if m := libEnv.FindStringSubmatch(env.Text()); m != nil {
			path := strings.Split(strings.TrimPrefix(m[1], "."), ".")
			if m[1] == "" {
				path = nil
			}
			if libdoc.Has(append(path, name)) {
				return true
			}
		}
		if _, ok := dialect.LookupBuiltin(name); ok && env.Text() == "builtins" {
			return true
		}
	}
	return false
}

// inlineOptions calls found for the last name of each option path set in the
// modules of a system's argument.
func inlineOptions(argument syntax.Node, index *options.Index, found func(segment, binding syntax.Node, name string)) {
	bindings := func(set syntax.Node) []syntax.Node {
		for _, child := range set.NamedChildren() {
			if child.Kind() == "binding_set" {
				return child.NamedChildren()
			}
		}
		return nil
	}
	var walk func(set syntax.Node, path []string)
	walk = func(set syntax.Node, path []string) {
		for _, binding := range bindings(syntax.Unwrap(set)) {
			if binding.Kind() != "binding" {
				continue
			}
			names, ok := syntax.StaticPath(binding.ChildByFieldName("attrpath"))
			if !ok {
				continue
			}
			full := append(slices.Clone(path), names...)
			if full[0] == "config" {
				full = full[1:]
			}
			segments := binding.ChildByFieldName("attrpath").NamedChildren()
			last := segments[len(segments)-1]
			if len(full) > 0 && last.Kind() == "identifier" && len(names[len(names)-1]) > 2 {
				isName := slices.ContainsFunc(index.Children(full[:len(full)-1]), func(c options.Child) bool { return c.Name == full[len(full)-1] })
				if isName {
					found(last, binding, full[len(full)-1])
				}
			}
			value := syntax.Unwrap(binding.ChildByFieldName("expression"))
			if strings.HasSuffix(value.Kind(), "attrset_expression") {
				walk(value, full)
			}
		}
	}
	for _, binding := range bindings(syntax.Unwrap(argument)) {
		if binding.Kind() != "binding" || binding.ChildByFieldName("attrpath").Text() != "modules" {
			continue
		}
		list := syntax.Unwrap(binding.ChildByFieldName("expression"))
		if list.Kind() != "list_expression" {
			continue
		}
		for _, element := range list.NamedChildren() {
			element = syntax.Unwrap(element)
			if element.Kind() == "function_expression" {
				element = syntax.Unwrap(element.ChildByFieldName("body"))
			}
			walk(element, nil)
		}
	}
}

// BenchmarkCompletionLongFile completes in the middle of a module of some 5,000
// lines, as it is and with the code around the cursor half typed.
func BenchmarkCompletionLongFile(b *testing.B) {
	block := func(i int) string {
		return fmt.Sprintf("  systemd.services.s%d = {\n    description = \"d\";\n    serviceConfig = mkIf true { A = \"x\"; };\n  };\n", i)
	}
	var half strings.Builder
	for i := range 625 {
		half.WriteString(block(i))
	}
	rest := strings.ReplaceAll(half.String(), "services.s", "services.t")
	for name, middle := range map[string]string{
		"option":          "  systemd.services.x = { de▮ = \"a\"; };\n",
		"option, open":    "  systemd.services.x = { de▮\n",
		"with lib":        "  x = opt▮;\n",
		"with lib, open":  "  x = (opt▮\n",
		"value":           "  networking.firewall.enable = ▮;\n",
		"value, open":     "  networking.firewall.enable = ▮\n",
		"with pkgs":       "  environment.systemPackages = with pkgs; [ ht▮ ];\n",
		"with pkgs, open": "  environment.systemPackages = with pkgs; [ ht▮\n",
	} {
		b.Run(name, func(b *testing.B) {
			src := "{ config, lib, pkgs, ... }:\nwith lib;\n{\n" + half.String() + middle + rest + "}\n"
			at := strings.Index(src, cursorMark)
			src = strings.Replace(src, cursorMark, "", 1)
			tree, err := syntax.Parse([]byte(src))
			if err != nil {
				b.Fatal(err)
			}
			pos := tree.PositionAt(at)
			root := b.TempDir()
			handler := newTestHandler()
			defer handler.Close()
			marshal := func(v any) json.RawMessage {
				text, err := json.Marshal(v)
				if err != nil {
					b.Fatal(err)
				}
				return text
			}
			uri := func(path string) string {
				uri, err := vfs.PathToURI(path)
				if err != nil {
					b.Fatal(err)
				}
				return uri
			}
			options, _ := filepath.Abs(filepath.Join("..", "analysis", "options", "testdata", "options.fixture.json"))
			packages, _ := filepath.Abs(filepath.Join("..", "analysis", "packages", "testdata", "packages.fixture.json"))
			doc := map[string]any{"uri": uri(filepath.Join(root, "a.nix")), "text": src}
			ask := func(method string, params any) any {
				answer, err := handler.Handle(context.Background(), method, marshal(params))
				if err != nil {
					b.Fatal(err)
				}
				return answer
			}
			ask("initialize", map[string]any{"rootUri": uri(root), "initializationOptions": map[string]any{"optionsPath": options, "packagesPath": packages}})
			ask("textDocument/didOpen", map[string]any{"textDocument": doc})
			if err := handler.WaitIdle(context.Background()); err != nil {
				b.Fatal(err)
			}
			params := map[string]any{"textDocument": doc, "position": map[string]int{"line": pos.Line, "character": pos.Character}}
			b.ReportAllocs()
			for b.Loop() {
				ask("textDocument/completion", params)
			}
		})
	}
}
