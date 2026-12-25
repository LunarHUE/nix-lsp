// Package growth holds tests that fail when a file twice as long takes much more
// than twice the work.
package growth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/codes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datadiag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/drvattrs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fixes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/links"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rename"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/rewrite"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/format"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/server"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// steps counts the executed function and loop bodies of the module's own code. It
// is nil unless TestGrowth has rerun this package with the overlay.
var steps *atomic.Int64

const (
	size     = 400
	maxRatio = 2.2
	// fewSteps is a count so low that a few steps of other goroutines change the
	// ratio. Lower counts are taken as this one.
	fewSteps = 100
)

func lines(n int, format string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.ReplaceAll(format, "#", fmt.Sprint(i)))
	}
	return b.String()
}

const hash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// chain binds a1 to an, each made from the one before.
func chain(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "  a%d = \"${a%d}\";\n", i, i-1)
	}
	return b.String()
}

// flakeLock locks the inputs of the "flake" shape. Each of them has its own copy
// of nixpkgs.
func flakeLock(n int) string {
	return `{"version":7,"root":"root","nodes":{"root":{"inputs":{` + lines(n, `"i#":"i#",`) + `"nixpkgs":"nixpkgs"}},` +
		lines(n, `"i#":{"inputs":{"nixpkgs":"n#"},"locked":{"type":"github","owner":"o","repo":"r#","rev":"abcdef0","lastModified":1}},`+
			`"n#":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"#"}},`) +
		`"nixpkgs":{"locked":{"type":"github","owner":"NixOS","repo":"nixpkgs","rev":"a"}}}}`
}

// shapes generates sources whose length is proportional to n.
var shapes = map[string]func(n int) string{
	"flat":         func(n int) string { return "{\n" + lines(n, "  a# = #;\n") + "}\n" },
	"nested":       func(n int) string { return "{\n" + lines(n, "  g# = { x = { y = 1; }; };\n") + "}\n" },
	"list":         func(n int) string { return "{ imports = [\n" + lines(n, "  ./x.nix\n") + "]; }\n" },
	"comments":     func(n int) string { return "{\n" + lines(n, "  /* hello */\n") + "}\n" },
	"one-line":     func(n int) string { return "{ " + lines(n, "a# = \"é\"; ") + "}\n" },
	"string":       func(n int) string { return "{ a = ''\n" + lines(n, "  echo ${x}\n") + "''; }\n" },
	"attrpath":     func(n int) string { return "{ a" + lines(n, ".b") + " = 1; }\n" },
	"formals":      func(n int) string { return "{ " + lines(n, "a#, ") + "... }: a1\n" },
	"inherit":      func(n int) string { return "let x = 1; in { inherit " + lines(n, "a# ") + "; }\n" },
	"undefined":    func(n int) string { return "{ lib, ... }: [\n" + lines(n, "  u# (with pkgs; v#)\n") + "]\n" },
	"let-used":     func(n int) string { return "let\n" + lines(n, "  a# = 1; b# = a#;\n") + "in b1\n" },
	"let-unused":   func(n int) string { return "let\n" + lines(n, "  a# = 1;\n") + "in 1\n" },
	"deep-attrs":   func(n int) string { return lines(n/4, "{a=") + "1" + lines(n/4, ";}") },
	"deep-parens":  func(n int) string { return lines(n/4, "(") + "a" + lines(n/4, ")") },
	"deep-let":     func(n int) string { return "let " + lines(n/4, "a# = q; in let\n") + "a = q; in q" },
	"deep-concat":  func(n int) string { return "[]" + lines(n/4, "\n++ [ ./x.nix ]") },
	"deep-apply":   func(n int) string { return "f" + lines(n/4, " 1") },
	"unclosed":     func(n int) string { return "{ config, ... }: {\n" + lines(n, "  a# = #;\n") },
	"deep-open":    func(n int) string { return lines(n, "{a=") },
	"wide-error":   func(n int) string { return "{ a =\n" + lines(n, " ) ;\n") + "}\n" },
	"bad-equals":   func(n int) string { return "{\n" + lines(n, "  x = = 1;\n") + "}\n" },
	"inherit-from": func(n int) string { return "let cfg = config.a; in {\n" + lines(n, "  inherit (cfg) a#;\n") + "}\n" },
	"open-inherit": func(n int) string {
		return "let cfg = config.a; in {\n" + lines(n/2, "  inherit (cfg) a#;\n") + "  inherit (cfg)\n" + lines(n/2, "  b# = { c = 1; };\n")
	},
	"used":  func(n int) string { return "let x = 1; in [\n" + lines(n, "  x { inherit x; }\n") + "]\n" },
	"calls": func(n int) string { return "{\n" + lines(n, "  a# = import ./x.nix { q = #; };\n") + "}\n" },
	"lib": func(n int) string {
		return "{ lib }: {\n" + lines(n, "  a# = lib.concatStringsSep \",\" [ ];\n") + "}\n"
	},
	"open-call": func(n int) string {
		return "{\n" + lines(n/2, "  a# = import ./x.nix { q = #; };\n") + "  b = import ./x.nix { \n" + lines(n/2, "  c# = import ./x.nix { q = #; };\n") + "}\n"
	},
	"open-lib": func(n int) string {
		return "{ lib }: {\n" + lines(n/2, "  a# = lib.id #;\n") + "  b = lib.\n" + lines(n/2, "  c# = lib.id #;\n") + "}\n"
	},
	"with-lib": func(n int) string {
		return "{ lib, pkgs, ... }: with lib; with pkgs; {\n" + lines(n, "  a# = mkI;\n") + "}\n"
	},
	"own-with": func(n int) string {
		return "let own = {\n" + lines(n/2, "  a# = { b = #; };\n") + "}; same = own; in with same; {\n" + lines(n/2, "  c# = a#;\n") + "}\n"
	},
	"open-with": func(n int) string {
		return "{ lib, pkgs, ... }: with lib; with pkgs; {\n" + lines(n/2, "  a# = mkIf;\n") + "  b = (mkI\n" + lines(n/2, "  c# = mkIf;\n") + "}\n"
	},
	"inline-modules": func(n int) string {
		return "{ outputs = { nixpkgs, ... }: { x = nixpkgs.lib.nixosSystem { modules = [\n" + lines(n, "  ({ pkgs, ... }: { a# = 1; ne })\n") + "]; }; }; }\n"
	},
	"open-inline": func(n int) string {
		return "{ outputs = { nixpkgs, ... }: { x = nixpkgs.lib.nixosSystem { modules = [\n" + lines(n/2, "  { a# = 1; }\n") + "  { a = 1; ne\n" + lines(n/2, "  { b# = 1; }\n") + "]; }; }; }\n"
	},
	"units": func(n int) string {
		return "{ lib, ... }: let deps = [\n" + lines(n/2, "  \"u#.service\"\n") + "]; in {\n" +
			lines(n/2, "  systemd.services.u# = { description = \"x\"; after = deps ++ [ \"a#.service\" ]; };\n") + "}\n"
	},
	"unit-names": func(n int) string {
		return "{ lib, ... }: let names = [\n" + lines(n/2, "  \"u#\"\n") + "]; in {\n" +
			lines(n/2, "  systemd.services = lib.genAttrs names (name: { after = map (n: \"${n}.service\") names; });\n") + "}\n"
	},
	"submodules": func(n int) string {
		return "{ config, ... }: { networking.wireguard.interfaces.wg0.peers = [\n" + lines(n, "  { a# = 1; ne }\n") + "]; }\n"
	},
	"fetchers": func(n int) string {
		return "{ fetchurl }: rec {\n  v = \"1\";\n" + lines(n, "  s# = fetchurl { url = \"https://e.org/${v}\"; hash = \""+hash+"\"; };\n") + "}\n"
	},
	"fetch-chain": func(n int) string {
		return "{ fetchurl }: let\n  a0 = \"1\";\n" + chain(n) + "in fetchurl { url = \"https://e.org/${a" + fmt.Sprint(n) + "}\"; hash = \"" + hash + "\"; }\n"
	},
	"flake": func(n int) string {
		return "{\n  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" + lines(n, "  inputs.i#.url = \"github:o/r#\";\n") + "  outputs = _: { };\n}\n"
	},
	"ignores": func(n int) string {
		// lines replaces every '#', so the comment signs come after.
		return strings.ReplaceAll("let\n"+lines(n, "  % nixls: ignore foo\n  a# = 1; % nixls: ignore unused-bindin\n")+"in 1\n", "%", "#")
	},
	// Text that lost its comment sign is one application, as deep as it is long.
	"text-errors": func(n int) string {
		return "{\n" + lines(n, "# hello\n") + lines(n/10, "  services.a# = = 1;\n") + "}\n"
	},
	"text-open": func(n int) string {
		return lines(n, "# hello\n") + lines(n, "{a=")
	},
	"with-list":  func(n int) string { return "with builtins; [\n" + lines(n, "  map\n") + "]\n" },
	"selects":    func(n int) string { return "{ pkgs }: [\n" + lines(n, "  pkgs.a#\n") + "]\n" },
	"derivation": func(n int) string { return "{ stdenv }: stdenv.mkDerivation {\n" + lines(n, "  a# = #;\n") + "}\n" },
	"own outputs": func(n int) string {
		return "{ outputs = { self, ... }: {\n" + lines(n, "  packages.x86_64-linux.a# = self.packages.x86_64-linux.b#;\n") + "}; }\n"
	},
	"no-semicolon": func(n int) string {
		return "{ config, ... }: {\n" + lines(n/10, "  services.openssh.a# = 1\n"+strings.Repeat("  b# = 1;\n", 9)) + "}\n"
	},
}

// input is one parsed shape plus what the stages need, built before counting.
type input struct {
	source   []byte
	path     string
	tree     *syntax.Tree
	scopes   *scopes.File
	repair   *syntax.RepairResult
	syntax   []syntax.Diagnostic
	middle   syntax.Position
	options  *options.Index
	handler  *server.Handler
	position json.RawMessage
}

func newInput(t testing.TB, source string) *input {
	t.Helper()
	in := &input{source: []byte(source), path: filepath.Join(t.TempDir(), "a.nix")}
	if err := os.WriteFile(in.path, in.source, 0o600); err != nil {
		t.Fatal(err)
	}
	// The file that most shapes import.
	if err := os.WriteFile(filepath.Join(filepath.Dir(in.path), "x.nix"), []byte("{ q, r ? 1 }: q"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if in.tree, err = syntax.Parse(in.source); err != nil {
		t.Fatal(err)
	}
	in.scopes = scopes.Analyze(in.tree)
	if in.repair, err = syntax.Repair(context.Background(), in.tree); err != nil {
		t.Fatal(err)
	}
	in.syntax = in.repair.Diagnostics()
	in.options, err = options.Parse(strings.NewReader(`{"services.openssh.enable":{"type":"boolean","loc":["services","openssh","enable"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	// Both sizes must ask about the same kind of token, so take the first name on
	// the middle line. A source on one line repeats one unit, so any name does.
	offset := len(source) / 2
	if count := strings.Count(source, "\n"); count > 1 {
		offset = in.tree.OffsetAt(syntax.Position{Line: count / 2})
	}
	if i := strings.IndexFunc(source[offset:], func(r rune) bool { return r >= 'a' && r <= 'z' }); i >= 0 {
		offset += i
	}
	in.middle = in.tree.PositionAt(offset)
	uri, err := vfs.PathToURI(in.path)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{"line": in.middle.Line, "character": in.middle.Character}
	in.position, err = json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     at,
		"positions":    []any{at},
		"newName":      "renamed",
		"range":        map[string]any{"start": at, "end": at},
		"context":      map[string]any{"includeDeclaration": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The document is open, so its facts are kept from one request to the next, and
	// its diagnostics are done, so nothing runs beside the counted request.
	in.handler = server.NewHandler()
	t.Cleanup(in.handler.Close)
	params, err := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": uri, "version": 1, "text": source},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.handler.Handle(context.Background(), lsp.MethodTextDocumentDidOpen, params); err != nil {
		t.Fatal(err)
	}
	if err := in.handler.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	return in
}

// stages lists the per-file work. A name holding a slash is an LSP request, which
// runs once before counting so that only the handler's own work is measured.
var stages = map[string]func(in *input){
	"parse":               func(in *input) { syntax.Parse(in.source) },
	"walk":                func(in *input) { in.tree.Walk(func(n syntax.Node) bool { n.Range(); return true }) },
	"syntax diagnostics":  func(in *input) { in.tree.Diagnostics() },
	"scopes":              func(in *input) { scopes.Analyze(in.tree) },
	"binding diagnostics": func(in *input) { static.BindingDiagnostics(in.scopes, in.tree) },
	"renamed options": func(in *input) {
		datadiag.RenamedOptionEdits(in.tree, in.options, renamed.Releases{NixOS: 1, HomeManager: 1})
	},
	"ignore rules": func(in *input) {
		rules := ignore.Parse(in.tree)
		rules.Filter(append(static.BindingDiagnostics(in.scopes, in.tree), rules.Unknown(codes.All())...))
	},
	"ignore insert": func(in *input) {
		ignore.Insert(in.tree, syntax.Diagnostic{Code: static.CodeBadInherit, Range: syntax.Range{Start: in.middle, End: in.middle}})
	},
	"read files": func(in *input) {
		mistakes.FileRefs(in.tree)
	},
	"mistakes": func(in *input) {
		mistakes.Check(in.tree, in.scopes, mistakes.Options{Module: true, Data: in.options})
	},
	"units": func(in *input) {
		file := units.Extract(in.tree, in.scopes)
		file.Typos(in.path, in.source, units.NewIndex(map[string]*units.File{in.path: file}), func(string) bool { return true })
	},
	"import edges": func(in *input) { imports.Refs(in.tree) },
	"all paths":    func(in *input) { imports.AllRefs(in.tree) },
	"flake inputs": func(in *input) { flake.AnalyzeInputs(in.tree) },
	"fetcher":      func(in *input) { fetchers.At(in.tree, in.scopes, in.middle) },
	"last fetcher": func(in *input) {
		fetchers.At(in.tree, in.scopes, in.tree.PositionAt(bytes.LastIndexByte(in.source, '=')))
	},
	"build hash":         func(in *input) { fetchers.BuildHashAt(in.tree, in.middle) },
	"locked hashes":      func(in *input) { fetchers.LockedHashes(in.tree, in.scopes) },
	"option diagnostics": func(in *input) { datadiag.OptionDiagnostics(in.tree, in.options) },
	"option types":       func(in *input) { datadiag.OptionTypeDiagnostics(in.tree, in.options) },
	"repair":             func(in *input) { syntax.Repair(context.Background(), in.tree) },
	"enrichment": func(in *input) {
		datadiag.EnrichSyntaxDiagnostics(in.tree, scopes.SyntaxErrors(in.repair), in.options, in.syntax)
	},
	"own output references": func(in *input) { outputs.References(in.tree, in.scopes) },
	"flake outputs": func(in *input) {
		outputs.Of(in.tree, in.scopes).Find([]string{"packages", "x86_64-linux", "a1"})
	},
	"option path":        func(in *input) { scopes.OptionPathAt(in.tree, in.middle) },
	"package path":       func(in *input) { in.scopes.PackageNameAt(in.tree, in.middle) },
	"completion context": func(in *input) { scopes.CompletionContextAt(in.scopes, in.tree, in.middle) },
	"completion module": func(in *input) {
		for tree := range scopes.CompletionTrees(in.tree, in.middle) {
			datadiag.IsModule(tree, in.options)
		}
	},
	"request/symbols":      request(lsp.MethodTextDocumentDocumentSymbol),
	"request/definition":   request(lsp.MethodTextDocumentDefinition),
	"request/hover":        request(lsp.MethodTextDocumentHover),
	"request/completion":   request(lsp.MethodTextDocumentCompletion),
	"request/highlight":    request(lsp.MethodTextDocumentDocumentHighlight),
	"request/references":   request(lsp.MethodTextDocumentReferences),
	"request/folding":      request(lsp.MethodTextDocumentFoldingRange),
	"request/code actions": request(lsp.MethodTextDocumentCodeAction),
	"request/links":        request(lsp.MethodTextDocumentDocumentLink),

	"request/signature help":      requestAt(lsp.MethodTextDocumentSignatureHelp, " { "),
	"request/argument completion": requestAt(lsp.MethodTextDocumentCompletion, " { "),
	"request/argument hover":      requestAt(lsp.MethodTextDocumentHover, " { "),
	"request/lib completion":      requestAt(lsp.MethodTextDocumentCompletion, "lib."),
	"request/value definition":    requestAt(lsp.MethodTextDocumentDefinition, " = "),
	"request/value hover":         requestAt(lsp.MethodTextDocumentHover, " = "),
	"request/lib hover":           requestAt(lsp.MethodTextDocumentHover, "lib."),
	"request/bare completion":     requestAt(lsp.MethodTextDocumentCompletion, "mkI"),
	"request/value completion":    requestAt(lsp.MethodTextDocumentCompletion, " = "),
	"request/module completion":   requestAt(lsp.MethodTextDocumentCompletion, "= 1; ne"),

	"request/remove unused": func(in *input) {
		var params map[string]any
		json.Unmarshal(in.position, &params)
		params["context"] = map[string]any{"only": []string{"source.removeUnused"}}
		data, _ := json.Marshal(params)
		in.handler.Handle(context.Background(), lsp.MethodTextDocumentCodeAction, data)
	},
	"rewrites of a list": func(in *input) {
		if i := bytes.IndexByte(in.source, '['); i >= 0 {
			rewrite.At(in.tree, in.scopes, in.tree.PositionAt(i), rewrite.Known{File: in.scopes})
		}
	},
	"links":                       func(in *input) { links.Links(in.tree) },
	"unused fixes":                func(in *input) { fixes.Unused(in.scopes, in.tree, syntax.Range{Start: in.middle, End: in.middle}) },
	"unused fixes of a selection": func(in *input) { fixes.Unused(in.scopes, in.tree, in.tree.Root().Range()) },
	"all unused":                  func(in *input) { fixes.AllUnused(in.scopes, in.tree) },
	"undefined names":             func(in *input) { fixes.Undefined(in.scopes, in.tree, in.tree.Root().Range(), allNames{}) },
	"formatter edits": func(in *input) {
		format.Edits(in.source, []byte(strings.ReplaceAll(string(in.source), "\n", "\n  ")))
		format.Edits(in.source, []byte(strings.Join(strings.Fields(string(in.source)), " ")))
		format.Edits(in.source, []byte(strings.ReplaceAll(string(in.source), ";", " ")))
		format.Edits(in.source, []byte(strings.Repeat("z ", len(in.source)/2)))
	},
	"rewrites": func(in *input) { rewrite.At(in.tree, in.scopes, in.middle, rewrite.Known{File: in.scopes}) },
	"rewrites of a with": func(in *input) {
		if i := bytes.Index(in.source, []byte("with ")); i >= 0 {
			rewrite.At(in.tree, in.scopes, in.tree.PositionAt(i), rewrite.Known{File: in.scopes})
		}
	},
	"name sources":         func(in *input) { in.scopes.NameSources(in.middle) },
	"derivation":           func(in *input) { drvattrs.At(in.tree, in.scopes, in.middle) },
	"derivation slot":      func(in *input) { drvattrs.SlotAt(in.tree, in.scopes, in.middle) },
	"request/prepare name": request(lsp.MethodTextDocumentPrepareRename),
	"request/rename":       request(lsp.MethodTextDocumentRename),
	"request/selection":    request(lsp.MethodTextDocumentSelectionRange),
	"callers": func(in *input) {
		(&rename.Argument{Name: "q", NewName: "renamed"}).Callers(context.Background(), rename.Workspace{
			Paths: []string{in.path},
			Read:  func(string) ([]byte, error) { return in.source, nil },
		}, filepath.Join(filepath.Dir(in.path), "x.nix"))
	},
}

// allNames knows every package and no command, so that every undefined name gets
// the longest treatment.
type allNames struct{}

func (allNames) Known(string) bool        { return true }
func (allNames) Commands(string) []string { return nil }

func request(method string) func(in *input) {
	return func(in *input) { in.handler.Handle(context.Background(), method, in.position) }
}

// requestAt asks about the end of the first mark from the middle on.
func requestAt(method, mark string) func(in *input) {
	return func(in *input) { in.ask(method, mark) }
}

func (in *input) ask(method, mark string) (any, error) {
	pos := in.middle
	from := in.tree.OffsetAt(pos)
	if i := bytes.Index(in.source[from:], []byte(mark)); i >= 0 {
		pos = in.tree.PositionAt(from + i + len(mark))
	}
	uri, err := vfs.PathToURI(in.path)
	if err != nil {
		return nil, err
	}
	params, err := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]int{"line": pos.Line, "character": pos.Character},
	})
	if err != nil {
		return nil, err
	}
	return in.handler.Handle(context.Background(), method, params)
}

// TestCallStages checks that the stages for calls measure an answer.
func TestCallStages(t *testing.T) {
	for _, tc := range []struct{ shape, method, mark string }{
		{"calls", lsp.MethodTextDocumentSignatureHelp, " { "},
		{"calls", lsp.MethodTextDocumentCompletion, " { "},
		{"calls", lsp.MethodTextDocumentHover, " { "},
		{"open-call", lsp.MethodTextDocumentSignatureHelp, " { "},
		{"open-call", lsp.MethodTextDocumentCompletion, " { "},
		{"lib", lsp.MethodTextDocumentCompletion, "lib."},
		{"lib", lsp.MethodTextDocumentHover, "lib."},
		{"open-lib", lsp.MethodTextDocumentCompletion, "lib."},
		{"with-lib", lsp.MethodTextDocumentCompletion, "mkI"},
		{"open-with", lsp.MethodTextDocumentCompletion, "mkI"},
		{"own-with", lsp.MethodTextDocumentDefinition, " = "},
		{"own-with", lsp.MethodTextDocumentHover, " = "},
		{"own-with", lsp.MethodTextDocumentCompletion, " = a"},
	} {
		if answer, err := newInput(t, shapes[tc.shape](20)).ask(tc.method, tc.mark); answer == nil || err != nil {
			t.Errorf("%s: %s after %q: got %v, %v", tc.shape, tc.method, tc.mark, answer, err)
		}
	}
}

// known lists the cases that still grow too fast, by "shape: stage", with the
// change that fixes each. Delete an entry once its case passes.
var known = map[string]string{
	"deep-let: scopes": "no step: a lookup visits every enclosing scope",
}

// checker compares the steps of one check at two sizes.
type checker func(name string, small, large int64)

// growthCase is a part of TestGrowth that shares no state with the others.
type growthCase struct {
	name string
	run  func(t *testing.T, check checker)
}

func growthCases() []growthCase {
	var cases []growthCase
	for _, shape := range sortedKeys(shapes) {
		cases = append(cases, growthCase{shape, func(t *testing.T, check checker) {
			small, large := newInput(t, shapes[shape](size)), newInput(t, shapes[shape](2*size))
			for _, stage := range sortedKeys(stages) {
				run := func(in *input) int64 {
					if strings.Contains(stage, "/") {
						stages[stage](in)
					}
					before := steps.Load()
					stages[stage](in)
					return steps.Load() - before
				}
				check(shape+": "+stage, run(small), run(large))
			}
		}})
	}
	cases = append(cases, growthCase{"workspace index", func(t *testing.T, check checker) {
		run := func(files int) int64 {
			dir := workspace(t, files)
			before := steps.Load()
			index(t, dir)
			return steps.Load() - before
		}
		check("workspace: index", run(size/2), run(size))
	}}, growthCase{"workspace edits", checkEdits})
	for name, method := range map[string]string{
		"lenses":       lsp.MethodTextDocumentCodeLens,
		"hints":        lsp.MethodTextDocumentInlayHint,
		"code actions": lsp.MethodTextDocumentCodeAction,
	} {
		cases = append(cases, growthCase{"root flake " + name, func(t *testing.T, check checker) {
			run := func(n int) int64 {
				handler, params := openFlake(t, n)
				defer handler.Close()
				ask := func() int {
					answer, err := handler.Handle(context.Background(), method, params)
					if err != nil {
						t.Fatal(err)
					}
					text, _ := json.Marshal(answer)
					return len(text)
				}
				if ask() < 10 {
					t.Errorf("flake: %s had no answer", name)
				}
				before := steps.Load()
				ask()
				return steps.Load() - before
			}
			check("root flake: "+name, run(size), run(2*size))
		}})
	}
	// Every process must number the cases alike.
	sort.Slice(cases, func(i, j int) bool { return cases[i].name < cases[j].name })
	return cases
}

// TestGrowth runs every stage on every shape at two sizes and compares the steps
// executed, never the time taken. It reruns this package on instrumented copies
// of the sources, passed to the go command as an overlay, in several processes
// that share the cases.
func TestGrowth(t *testing.T) {
	cases := growthCases()
	if steps == nil {
		claims := t.TempDir()
		rerun(t, maxWorkers, 10*time.Minute, claimsEnv+"="+claims)
		checked := map[string]bool{}
		for i, c := range cases {
			names, err := os.ReadFile(claimFile(claims, i))
			if err != nil || len(names) == 0 {
				t.Errorf("%s: no worker finished it: %v", c.name, err)
			}
			for name := range strings.Lines(string(names)) {
				checked[strings.TrimSuffix(name, "\n")] = true
			}
		}
		t.Logf("%d checks in %d cases", len(checked), len(cases))
		for name := range known {
			if !checked[name] {
				t.Errorf("%s is listed in known but was not run", name)
			}
		}
		return
	}
	// Tables that are made on first use would count for the first small input, and
	// hide growth there. Which case is first differs from run to run.
	t.Run("warm up", func(t *testing.T) {
		for _, shape := range sortedKeys(shapes) {
			in := newInput(t, shapes[shape](20))
			for _, stage := range sortedKeys(stages) {
				stages[stage](in)
			}
		}
	})
	for i, c := range cases {
		file, mine := claim(t, i)
		if !mine {
			continue
		}
		// A subtest closes its servers when it ends, so that they do not pile up.
		t.Run(c.name, func(t *testing.T) {
			var names strings.Builder
			c.run(t, func(name string, small, large int64) {
				fmt.Fprintln(&names, name)
				ratio := float64(large) / float64(max(small, fewSteps))
				step, isKnown := known[name]
				switch {
				case ratio > maxRatio && !isKnown:
					t.Errorf("%s: %d steps became %d at twice the size, ratio %.1f", name, small, large, ratio)
				case ratio <= maxRatio && isKnown:
					t.Errorf("%s: passes now, delete it from known (%s)", name, step)
				}
			})
			if err := os.WriteFile(file, []byte(names.String()), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// openFlake opens a workspace whose root flake has n locked inputs. The returned
// params ask about the whole file, or for actions about its middle.
func openFlake(t testing.TB, n int) (*server.Handler, json.RawMessage) {
	t.Helper()
	dir := t.TempDir()
	source := shapes["flake"](n)
	for name, content := range map[string]string{"flake.nix": source, "flake.lock": flakeLock(n)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	uri, err := vfs.PathToURI(filepath.Join(dir, "flake.nix"))
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range":        map[string]any{"start": map[string]any{"line": n / 2, "character": 12}, "end": map[string]any{"line": n/2 + 1, "character": 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return openWorkspace(t, dir), params
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// workspace writes a directory of small files and returns its path.
func workspace(t testing.TB, files int) string {
	t.Helper()
	dir := t.TempDir()
	for i := range files {
		path := filepath.Join(dir, fmt.Sprintf("f%d.nix", i))
		writeOld(t, path, shapes["nested"](5))
	}
	return dir
}

// writeOld writes a file with an old date. The server does less for a file that is a
// moment old, so the steps would depend on the speed of the machine.
func writeOld(t testing.TB, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Time{}, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
}

// index opens dir as a workspace, waits for the initial indexing and closes it.
func index(t testing.TB, dir string) {
	t.Helper()
	openWorkspace(t, dir).Close()
}

// openWorkspace opens dir as a workspace and waits for the initial indexing.
func openWorkspace(t testing.TB, dir string) *server.Handler {
	t.Helper()
	uri, err := vfs.PathToURI(dir)
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(map[string]any{
		"rootUri":               uri,
		"initializationOptions": map[string]string{"optionsPath": "off", "packagesPath": "off"},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := server.NewHandler()
	if _, err := handler.Handle(context.Background(), lsp.MethodInitialize, params); err != nil {
		t.Fatal(err)
	}
	if err := handler.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	return handler
}

func BenchmarkStage(b *testing.B) {
	for _, shape := range []string{"flat", "comments", "one-line", "deep-attrs", "no-semicolon"} {
		in := newInput(b, shapes[shape](2000))
		for _, stage := range []string{"walk", "syntax diagnostics", "scopes", "enrichment"} {
			b.Run(shape+"/"+stage, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					stages[stage](in)
				}
			})
		}
	}
}

func BenchmarkIndex(b *testing.B) {
	dir := workspace(b, 500)
	b.ReportAllocs()
	for b.Loop() {
		index(b, dir)
	}
}
