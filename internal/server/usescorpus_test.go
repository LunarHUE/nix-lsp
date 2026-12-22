package server

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// TestReferencesCorpus checks on real code that references and definition agree. For
// a sample of uses, the references of the definition must include the use. For those
// and for a sample of definitions, every reference must lead back.
func TestReferencesCorpus(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to compare references with definition")
	}
	for _, repo := range []string{"Mic92__dotfiles", "NotAShelf__nyx", "ryan4yin__nix-config", "nix-community__nixvim", "nix-community__home-manager", "NixOS__nixpkgs"} {
		t.Run(repo, func(t *testing.T) {
			handler := newTestHandler()
			defer handler.Close()
			root := filepath.Join(corpus, "repos", repo)
			handler.Handle(context.Background(), "initialize", mustJSON(t, map[string]any{"rootUri": mustURI(t, root)}))
			if err := handler.WaitIdle(context.Background()); err != nil {
				t.Fatal(err)
			}
			c := usesCheck{t: t, handler: handler, root: root}
			c.run()
		})
	}
}

type usesCheck struct {
	t       *testing.T
	handler *Handler
	root    string
	times   []time.Duration
	// back counts the references that lead back, and included the uses that the
	// references of their definition have, each out of a total.
	back, backOf, included, includedOf, skipped int
	bad                                         []string
}

const usesBudget = 20 * time.Second // for each half of the check

func (c *usesCheck) run() {
	random := rand.New(rand.NewPCG(1, 2))
	files := slices.DeleteFunc(slices.Clone(c.handler.keeper.State().Files), func(p string) bool { return filepath.Ext(p) != ".nix" })
	idle := rssNow()
	for start := time.Now(); time.Since(start) < usesBudget && c.includedOf < 300; {
		uri, names := c.names(files[random.IntN(len(files))], "select_expression", "inherit_from", "path_expression")
		random.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		for _, at := range names[:min(len(names), 6)] {
			for _, to := range c.definition(uri, at) {
				if to.URI == uri || !c.inside(to.URI) {
					continue
				}
				if to.Range == (protocolRange{}) && (c.nameAtTop(to.URI) || filepath.Base(to.URI) == "flake.nix") {
					c.skipped++ // `args: ...` starts with a variable, and `self` is no import
					continue
				}
				uses := c.references(to.URI, syntax.Position(to.Range.Start), syntax.Position(to.Range.End))
				c.includedOf++
				if slices.ContainsFunc(uses, func(l Location) bool { return l.URI == uri && holds(l, at) }) {
					c.included++
				} else {
					c.bad = append(c.bad, "missing "+c.place(uri, at)+" from "+c.place(to.URI, syntax.Position(to.Range.Start)))
				}
				// `inherit a;` exports a variable, whose uses lead to the variable.
				c.leadBack(uses, append(c.definition(to.URI, beforeEnd(syntax.Range{Start: syntax.Position(to.Range.Start), End: syntax.Position(to.Range.End)})), to))
				break
			}
		}
	}
	for start, n := time.Now(), 0; time.Since(start) < usesBudget && n < 300; {
		uri, names := c.names(files[random.IntN(len(files))], "binding")
		if len(names) == 0 {
			continue
		}
		n++
		at := names[random.IntN(len(names))]
		here := Location{URI: uri, Range: protocolRange{Start: protocolPosition(at), End: protocolPosition(at)}}
		c.leadBack(c.references(uri, at, at), append(c.definition(uri, at), here))
	}
	runtime.GC()
	time.Sleep(3 * time.Second)
	slices.Sort(c.times)
	c.t.Logf("%d files, %d requests: median %v, 90%% %v, slowest %v", len(files), len(c.times),
		c.times[len(c.times)/2], c.times[len(c.times)*9/10], c.times[len(c.times)-1])
	c.t.Logf("uses included %d of %d (%d skipped), references that lead back %d of %d", c.included, c.includedOf, c.skipped, c.back, c.backOf)
	c.t.Logf("memory %d MB before, %d MB after, peak %d MB", idle>>20, rssNow()>>20, peakRSS()>>20)
	for _, bad := range c.bad[:min(len(c.bad), 25)] {
		c.t.Log(bad)
	}
	if c.back*100 < c.backOf*99 || c.included*100 < c.includedOf*97 {
		c.t.Error("references and definition disagree")
	}
}

// names returns the last position of every name that nodes of kinds in a file have.
func (c *usesCheck) names(path string, kinds ...string) (uri string, at []syntax.Position) {
	uri = mustURI(c.t, path)
	doc, err := c.handler.document(context.Background(), uri)
	if err != nil || doc == nil {
		return uri, nil
	}
	doc.tree.Walk(func(n syntax.Node) bool {
		if !slices.Contains(kinds, n.Kind()) {
			return true
		}
		if n.Kind() == "path_expression" {
			at = append(at, n.Range().Start)
		}
		for _, field := range []string{"attrpath", "attrs"} {
			for _, name := range syntax.AttrPathOf(n.ChildByFieldName(field)) {
				at = append(at, beforeEnd(name.Range()))
			}
		}
		return true
	})
	return uri, at
}

func beforeEnd(r syntax.Range) syntax.Position {
	if r.End.Character == 0 || r.Start == r.End {
		return r.Start
	}
	return syntax.Position{Line: r.End.Line, Character: r.End.Character - 1}
}

func holds(l Location, at syntax.Position) bool {
	return !positionLess(at, syntax.Position(l.Range.Start)) && !positionLess(syntax.Position(l.Range.End), at)
}

func (c *usesCheck) inside(uri string) bool {
	path, err := vfs.URIToPath(uri)
	return err == nil && filepath.Ext(path) == ".nix" && strings.HasPrefix(path, c.root)
}

func (c *usesCheck) nameAtTop(uri string) bool {
	doc, err := c.handler.document(context.Background(), uri)
	if err != nil || doc == nil {
		return false
	}
	names, err := doc.file.Scopes(context.Background())
	if err != nil {
		return false
	}
	_, ok := names.SymbolAt(syntax.Position{})
	return ok
}

func (c *usesCheck) definition(uri string, at syntax.Position) []Location {
	result, err := c.handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, positionParams(c.t, uri, at.Line, at.Character))
	if err != nil {
		c.t.Fatal(err)
	}
	switch result := result.(type) {
	case *Location:
		if result != nil {
			return []Location{*result}
		}
	case []Location:
		return result
	}
	return nil
}

func (c *usesCheck) references(uri string, start, end syntax.Position) []Location {
	at, began := beforeEnd(syntax.Range{Start: start, End: end}), time.Now()
	found := requestReferences(c.t, c.handler, uri, at.Line, at.Character, false)
	took := time.Since(began).Round(time.Millisecond)
	if c.times = append(c.times, took); took > 3*time.Second {
		c.t.Logf("slow: %v for %d references of %s", took, len(found), c.place(uri, at))
	}
	return found
}

// leadBack checks a few of uses, since popular names have thousands.
func (c *usesCheck) leadBack(uses, to []Location) {
	for _, use := range uses[:min(len(uses), 8)] {
		at := beforeEnd(syntax.Range{Start: syntax.Position(use.Range.Start), End: syntax.Position(use.Range.End)})
		c.backOf++
		if slices.ContainsFunc(c.definition(use.URI, at), func(l Location) bool {
			return slices.ContainsFunc(to, func(want Location) bool {
				return l.URI == want.URI && (holds(l, syntax.Position(want.Range.End)) || holds(want, syntax.Position(l.Range.End)))
			})
		}) {
			c.back++
		} else {
			c.bad = append(c.bad, "no way back from "+c.place(use.URI, at)+" to "+c.place(to[0].URI, syntax.Position(to[0].Range.Start)))
		}
	}
}

func (c *usesCheck) place(uri string, at syntax.Position) string {
	return places(c.t, c.root, []Location{{URI: uri, Range: protocolRange{Start: protocolPosition(at)}}})
}

// rssNow returns the memory this process has now, in bytes, or 0 off Linux.
func rssNow() int {
	status, _ := os.ReadFile("/proc/self/statm")
	fields := strings.Fields(string(status))
	if len(fields) < 2 {
		return 0
	}
	pages := 0
	for _, digit := range fields[1] {
		pages = pages*10 + int(digit-'0')
	}
	return pages * os.Getpagesize()
}
