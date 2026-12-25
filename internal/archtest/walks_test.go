package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A feature that follows a name in its own way soon disagrees with the others about
// where the name comes from. So only these packages look at the nodes that names go
// through. Others ask scopes.NameAt, File.Origin, File.ResolveName or File.LibPath.
var (
	walkOwners = []string{"internal/syntax", "internal/analysis/scopes"}
	walkKinds  = []string{"binding", "inherit_from", "select_expression"}
)

// knownWalks lists the functions that looked at those nodes when the rule was
// written, by file. Like known, it can only get shorter.
var knownWalks = map[string]string{
	// The search for uses starts from the name that a set defines, not from one that
	// is read.
	"internal/server/usesimport.go": "attrDefinitionAt find passed pathFromTop",
	"internal/server/usesoption.go": "isModuleBinding modulePath optionNames",

	// Options are found by the path of the bindings around a name, not by its value.
	"internal/server/nixpkgsjump.go":        "otherModule setsHome",
	"internal/analysis/nixpkgs/option.go":   "Declaration enclosing",
	"internal/analysis/datadiag/options.go": "declaredOptions enumerate",
	"internal/analysis/renamed/gen/read.go": "entries eval lastName readOptions",

	// The outline lists every binding.
	"internal/server/features.go": "bindingSetSymbols",

	// These evaluate, so they carry the environment of a call or read plain values,
	// which Origin does not have.
	"internal/analysis/outputs/value.go":      "attribute look stepSet",
	"internal/analysis/outputs/references.go": "chain visit",
	"internal/analysis/fetchers/eval.go":      "member resolve",
	"internal/analysis/fetchers/fetchers.go":  "BuildHashAt fetch fetcher hashField lastName",
	"internal/analysis/rename/flow.go":        "indexPaths next passed",
	"internal/analysis/libdoc/gen.go":         "bind read",
	"internal/analysis/optiondecl/eval.go":    "attrset eval",
	"internal/analysis/optiondecl/modules.go": "follow helperNodes moduleNodes set takesOwnModules",

	// These need a guess where the file alone cannot tell, or the spelling of a name.
	"internal/analysis/drvattrs/builder.go": "builder lastName names",
	"internal/analysis/diag/guards.go":      "bindings calledName resolve subjectAt walk",
	"internal/analysis/nixpkgs/library.go":  "definition",
	"internal/analysis/nixpkgs/package.go":  "selection",
	"internal/analysis/rename/callers.go":   "isCallPackage",
	"internal/server/buildhash.go":          "hashQuery",

	// These change the text of a binding or a selection.
	"internal/analysis/fixes/parameters.go": "addPassed passed",
	"internal/analysis/fixes/undefined.go":  "selected",
	"internal/analysis/fixes/unused.go":     "Unused duplicate follow",
	"internal/analysis/rename/plan.go":      "checkKeys",
	"internal/analysis/rename/write.go":     "defines findConversions parens simple source writeConverted",
	"internal/analysis/rewrite/binding.go":  "Flatten Inherit bindingAt entry merges",
	"internal/analysis/rewrite/rewrite.go":  "part pathOf",
	"internal/analysis/rewrite/with.go":     "UseWith",

	// These check how a binding or a selection is written.
	"internal/analysis/attrset/attrset.go":    "add defAt entryNames",
	"internal/analysis/datadiag/packages.go":  "PackageDiagnostics definedNames",
	"internal/analysis/datadiag/renamed.go":   "set",
	"internal/analysis/drvattrs/at.go":        "call enclosingSet",
	"internal/analysis/drvattrs/slot.go":      "underLicenses",
	"internal/analysis/flake/dedupe.go":       "search",
	"internal/analysis/flake/inputs.go":       "AnalyzeInputs applyLeaves collectNestedInputs",
	"internal/analysis/mistakes/files.go":     "boundName",
	"internal/analysis/mistakes/imports.go":   "isModulePosition value",
	"internal/analysis/mistakes/listcall.go":  "listCall",
	"internal/analysis/mistakes/mistakes.go":  "lastName pathTo run",
	"internal/analysis/mistakes/mixed.go":     "mixedModule",
	"internal/analysis/mistakes/overlay.go":   "overlay",
	"internal/analysis/mistakes/systemd.go":   "moveKey outermost",
	"internal/analysis/signature/function.go": "DocAbove",
	"internal/analysis/static/dialect.go":     "builtinDiagnostics syntaxDiagnostics",
	"internal/eval/errors.go":                 "Locate",
}

func TestOnlyScopesFollowsNames(t *testing.T) {
	found := map[string][]string{}
	eachGoFile(t, "../..", func(file string, _ *token.FileSet, parsed *ast.File) {
		if strings.HasSuffix(file, "_test.go") || slices.ContainsFunc(walkOwners, func(dir string) bool { return within(file, dir) }) {
			return
		}
		if names := walks(parsed); names != nil {
			found[file] = names
		}
	})
	for file, names := range found {
		for _, name := range names {
			if !slices.Contains(strings.Fields(knownWalks[file]), name) {
				t.Errorf("%s: %s follows bindings or selections by hand. Use scopes.NameAt, File.Origin or File.ResolveName", file, name)
			}
		}
	}
	for file, names := range knownWalks {
		for _, name := range strings.Fields(names) {
			if !slices.Contains(found[file], name) {
				t.Errorf("%s: %s no longer needs its place in knownWalks: remove it", file, name)
			}
		}
	}
}

func TestWalks(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`func f(n Node) bool { return n.Kind() == "binding" }`, "f"},
		{`func (h H) f(n Node) { switch n.Kind() { case "x", "inherit_from": } }`, "f"},
		{`var kinds = []string{"select_expression"}`, "kinds"},
		{"const kind = `binding`", "kind"},
		{`func f() string { return "a binding" }; func g() { print("binding") }`, "g"},
		{`func f(n Node) bool { return n.Kind() == "attrset_expression" }`, ""},
	} {
		parsed, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+tc.source, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(walks(parsed), " "); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.source, got, tc.want)
		}
	}
}

// walks returns the functions and variables in file that name one of walkKinds.
func walks(file *ast.File) []string {
	var names []string
	for _, decl := range file.Decls {
		name := ""
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				name = n.Name.Name
			case *ast.ValueSpec:
				if _, function := decl.(*ast.FuncDecl); !function {
					name = n.Names[0].Name
				}
			case *ast.BasicLit:
				text, _ := strconv.Unquote(n.Value)
				if slices.Contains(walkKinds, text) && !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
			return true
		})
	}
	return names
}
