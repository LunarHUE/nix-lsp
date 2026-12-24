package codes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/shellcode"
)

var codeName = regexp.MustCompile(`^Code[A-Z]`)

// TestAllIsComplete reads the Code* constants from the source of every analysis
// package and compares them with the list.
func TestAllIsComplete(t *testing.T) {
	var defined []string
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range spec.Names {
				if !codeName.MatchString(name.Name) || i >= len(spec.Values) {
					continue
				}
				if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					code, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Errorf("%s: %v", path, err)
					}
					defined = append(defined, code)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	all := All()
	if len(defined) < 10 {
		t.Fatalf("found only %d constants: %v", len(defined), defined)
	}
	for _, code := range defined {
		if !slices.Contains(all, code) {
			t.Errorf("code %q is missing from All", code)
		}
		if shellcode.IsCode(code) {
			t.Errorf("code %q looks like one of ShellCheck, which All leaves out", code)
		}
	}
	for _, code := range all {
		if !slices.Contains(defined, code) {
			t.Errorf("All lists %q, which no package defines", code)
		}
	}
}
