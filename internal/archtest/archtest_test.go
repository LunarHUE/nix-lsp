// Package archtest fails when a package imports one that its layer must not
// depend on. Only production files count: tests may import what they need.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/wesleybaldwin/nix-lsp/"

// Packages are named by their directory, such as "internal/analysis/scopes".
var rules = []struct {
	name   string
	breaks func(from, to string) bool
}{
	{"lsp, memo, textpos and vfs import nothing internal", func(from, to string) bool {
		switch from {
		case "internal/lsp", "internal/memo", "internal/textpos", "internal/vfs":
			return true
		}
		return false
	}},
	{"syntax imports only textpos", func(from, to string) bool {
		return from == "internal/syntax" && to != "internal/textpos"
	}},
	{"only cmd imports server", func(from, to string) bool {
		return to == "internal/server" && !within(from, "cmd")
	}},
	{"only cmd and server import lsp", func(from, to string) bool {
		return to == "internal/lsp" && !within(from, "cmd") && from != "internal/server"
	}},
	{"project does not import analysis", func(from, to string) bool {
		return from == "internal/project" && within(to, "internal/analysis")
	}},
	{"only tests import testkit", func(from, to string) bool {
		return within(to, "internal/testkit") && !within(from, "internal/testkit")
	}},
}

// known lists the imports that already broke a rule when it was written. Do not
// add to it. An entry that no longer matches an import fails the test, so the
// list can only get shorter.
var known = map[string]bool{
	// The keeper resolves import paths to learn which files the workspace needs.
	"internal/project -> internal/analysis/imports": true,
}

func TestImportBoundaries(t *testing.T) {
	packages := map[string]bool{}
	found := map[string]bool{}
	eachImport(t, "../..", func(from, to string) {
		packages[from] = true
		rule := broken(from, to)
		if rule == "" {
			return
		}
		edge := from + " -> " + to
		if !known[edge] && !found[edge] {
			t.Errorf("%s breaks the rule %q", edge, rule)
		}
		found[edge] = true
	})
	for edge := range known {
		if !found[edge] {
			t.Errorf("%s is gone: remove it from known", edge)
		}
	}
	if len(packages) < 10 {
		t.Fatalf("only %d packages have internal imports, so the walk missed some", len(packages))
	}
}

func TestRules(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		broken   bool
	}{
		{"internal/lsp", "internal/textpos", true},
		{"internal/syntax", "internal/textpos", false},
		{"internal/syntax", "internal/vfs", true},
		{"internal/analysis/scopes", "internal/server", true},
		{"internal/analysis/scopes", "internal/lsp", true},
		{"internal/analysis/scopes", "internal/syntax", false},
		{"internal/server", "internal/lsp", false},
		{"cmd/nixls", "internal/server", false},
		{"internal/project", "internal/analysis/facts", true},
		{"internal/server", "internal/testkit/lspcheck", true},
		{"internal/testkit/lspcheck", "internal/textpos", false},
	} {
		if got := broken(tc.from, tc.to); (got != "") != tc.broken {
			t.Errorf("%s -> %s: rule %q, want broken = %v", tc.from, tc.to, got, tc.broken)
		}
	}
}

// broken returns the name of the first rule that the import breaks, or "".
func broken(from, to string) string {
	for _, rule := range rules {
		if rule.breaks(from, to) {
			return rule.name
		}
	}
	return ""
}

func within(pkg, dir string) bool {
	return pkg == dir || strings.HasPrefix(pkg, dir+"/")
}

// eachImport calls visit for every import of one of the module's own packages
// in the production files under root/cmd and root/internal.
func eachImport(t *testing.T, root string, visit func(from, to string)) {
	t.Helper()
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			for _, spec := range parsed.Imports {
				target, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if to, ok := strings.CutPrefix(target, module); ok {
					visit(path.Dir(filepath.ToSlash(rel)), to)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
