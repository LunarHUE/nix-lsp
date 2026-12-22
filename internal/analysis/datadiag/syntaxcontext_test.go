package datadiag

import (
	"context"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// userSnippetModule is the misclassification report's exact buffer (a wg0
// submodule binding missing the `;` after its inner brace) in its module
// wrapper. The parser reports one missing-';' syntax error on the wg0 binding.
const userSnippetModule = "{ config, ... }:\n{\n  networking.wireguard.interfaces = {\n    wg0 = {\n      \n    }\n  };\n}\n"

// enriched parses src, takes its real parse diagnostics, and runs the
// enrichment against the shared fixture index.
func enriched(t *testing.T, src string) ([]syntax.Diagnostic, []syntax.Diagnostic) {
	t.Helper()
	tree := mustParse(t, src)
	errors, in := syntaxErrors(t, tree)
	return in, EnrichSyntaxDiagnostics(tree, errors, loadOptionsIndex(t), in)
}

func syntaxErrors(t *testing.T, tree *syntax.Tree) ([]scopes.SyntaxError, []syntax.Diagnostic) {
	t.Helper()
	repair, err := syntax.Repair(context.Background(), tree)
	if err != nil {
		t.Fatal(err)
	}
	return scopes.SyntaxErrors(repair), repair.Diagnostics()
}

// TestHintSkipsLetAndBrokenRegions: a `let` binding is not an option, and a
// region that stays broken after repair has no reliable path.
func TestHintSkipsLetAndBrokenRegions(t *testing.T) {
	for _, src := range []string{
		"{ config, ... }:\n{\n  networking.wireguard.interfaces = let\n    lan = {\n    }\n    wan = { };\n  in { };\n}\n",
		"{ config, ... }:\n{\n  networking.firewall = {\n    enable = true;\n    )\n  };\n}\n",
	} {
		in, out := enriched(t, src)
		if len(in) == 0 {
			t.Errorf("no syntax error in %q", src)
		}
		for i := range out {
			if out[i].Message != in[i].Message {
				t.Errorf("%q\ngot the hint %q", src, out[i].Message)
			}
		}
	}
}

func TestEnrichSyntaxUserSnippetAddsOptionGuidance(t *testing.T) {
	in, out := enriched(t, userSnippetModule)
	if len(out) != 1 {
		t.Fatalf("got %d diagnostics, want 1: %+v", len(out), out)
	}
	want := "syntax error: missing ';' after binding — networking.wireguard.interfaces.wg0 accepts options like ips, peers, privateKey"
	if out[0].Message != want {
		t.Errorf("message = %q, want %q", out[0].Message, want)
	}
	// Only the message changes: same range, code, severity, count.
	if out[0].Range != in[0].Range || out[0].Code != in[0].Code || out[0].Severity != in[0].Severity {
		t.Errorf("enrichment changed more than the message: in=%+v out=%+v", in[0], out[0])
	}
	// The input slice is never mutated (it may be memoized upstream).
	if strings.Contains(in[0].Message, "accepts options") {
		t.Errorf("input diagnostic mutated in place: %q", in[0].Message)
	}
}

// TestEnrichSyntaxSwallowedBindingGroupResolves covers a missing ';' after a
// `networking.firewall = { ... }` group whose recovery swallows the following
// binding. Enrichment now walks the repaired tree (clean binding nesting) to find
// the enclosing option path, and this pins that the group path still resolves to
// its children hint through the repaired-tree path.
func TestEnrichSyntaxSwallowedBindingGroupResolves(t *testing.T) {
	src := "{ config, ... }:\n{\n  networking.firewall = {\n    enable = true;\n  }\n  services.openssh.enable = true;\n}\n"
	in, out := enriched(t, src)
	if len(in) == 0 {
		t.Fatal("probe produced no syntax error; recovery changed")
	}
	found := false
	for i := range out {
		if strings.Contains(out[i].Message, "networking.firewall accepts options like") {
			found = true
			if !strings.Contains(out[i].Message, "allowedTCPPorts") || !strings.Contains(out[i].Message, "enable") {
				t.Errorf("hint missing expected children: %q", out[i].Message)
			}
		}
	}
	if !found {
		t.Errorf("no enrichment resolved the enclosing option path on the repaired tree; messages: %+v", out)
	}
}

func TestEnrichSyntaxNonModuleFileUnchanged(t *testing.T) {
	// The same broken shape in a bare data attrset (no config formal, no exact
	// option hits) fails the module gate: messages stay untouched.
	src := "{\n  foo.bar.baz = {\n    qux = {\n      \n    }\n  };\n}\n"
	in, out := enriched(t, src)
	if len(in) == 0 {
		t.Fatal("probe source produced no syntax errors; test needs one")
	}
	for i := range out {
		if out[i].Message != in[i].Message {
			t.Errorf("message %d changed to %q despite failed module gate", i, out[i].Message)
		}
	}
}

func TestEnrichSyntaxUnresolvablePathUnchanged(t *testing.T) {
	// Module gate passes (config formal), but the enclosing path names no known
	// option group, so the error keeps its plain message.
	src := "{ config, ... }:\n{\n  totally.unknown.thing = {\n    sub = {\n      \n    }\n  };\n}\n"
	in, out := enriched(t, src)
	if len(in) == 0 {
		t.Fatal("probe source produced no syntax errors; test needs one")
	}
	for i := range out {
		if out[i].Message != in[i].Message {
			t.Errorf("message %d changed to %q for an unresolvable path", i, out[i].Message)
		}
	}
}

func TestEnrichSyntaxErrorOutsideBindingUnchanged(t *testing.T) {
	// A parse error at the top level of a module (not inside any binding) has no
	// enclosing option path; nothing is appended.
	src := "{ config, ... }:\n{\n  networking.firewall.enable = true;\n  ;\n}\n"
	in, out := enriched(t, src)
	if len(in) == 0 {
		t.Skip("probe produced no syntax error; recovery changed")
	}
	for i := range out {
		if out[i].Message != in[i].Message {
			t.Errorf("message %d changed to %q for an error outside bindings", i, out[i].Message)
		}
	}
}

func TestEnrichSyntaxNilInputsUnchanged(t *testing.T) {
	tree := mustParse(t, userSnippetModule)
	errors, in := syntaxErrors(t, tree)
	if out := EnrichSyntaxDiagnostics(nil, errors, loadOptionsIndex(t), in); len(out) != len(in) || out[0].Message != in[0].Message {
		t.Errorf("nil tree changed diagnostics: %+v", out)
	}
	if out := EnrichSyntaxDiagnostics(tree, errors, nil, in); len(out) != len(in) || out[0].Message != in[0].Message {
		t.Errorf("nil index changed diagnostics: %+v", out)
	}
	if out := EnrichSyntaxDiagnostics(tree, errors, loadOptionsIndex(t), nil); out != nil {
		t.Errorf("nil diags = %+v, want nil", out)
	}
}

func TestOptionChildrenHintCapsAndSorts(t *testing.T) {
	// A synthetic index with six children under a group: the hint lists the first
	// four alphabetically.
	index := mustIndex(t, `{
	  "g.f": {"loc":["g","f"],"type":"boolean"},
	  "g.e": {"loc":["g","e"],"type":"boolean"},
	  "g.d": {"loc":["g","d"],"type":"boolean"},
	  "g.c": {"loc":["g","c"],"type":"boolean"},
	  "g.b": {"loc":["g","b"],"type":"boolean"},
	  "g.a": {"loc":["g","a"],"type":"boolean"}
	}`)
	root, ok := index.Root()
	if !ok {
		t.Fatal("index has no root")
	}
	hint, ok := optionChildrenHint(root, []string{"g"})
	if !ok {
		t.Fatal("optionChildrenHint = !ok, want a hint")
	}
	if want := "g accepts options like a, b, c, d"; hint != want {
		t.Errorf("hint = %q, want %q", hint, want)
	}
}
