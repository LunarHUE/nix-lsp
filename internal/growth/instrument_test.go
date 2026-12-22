package growth

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const module = "github.com/wesleybaldwin/nix-lsp"

// The counting code exists only in the overlay writeOverlay builds, so nothing in
// the repository, and nothing in a production build, refers to it.
const (
	workSource = `package work

import "sync/atomic"

var Steps atomic.Int64

// Index charges an indexed child fetch what it costs in C, which counts siblings
// from the first one.
func Index(i int) int { Steps.Add(int64(i)); return i }
`
	enableSource = `package growth

import "` + module + `/internal/growth/work"

func init() { steps = &work.Steps }
`
)

// writeOverlay writes a "go test -overlay" file into dir. In it, every function
// and loop body of the module's non-test code counts one step per execution.
func writeOverlay(dir string) (string, error) {
	internal, err := filepath.Abs("..")
	if err != nil {
		return "", err
	}
	replace := map[string]string{}
	add := func(target, source string) error {
		copied := filepath.Join(dir, fmt.Sprintf("%d.go", len(replace)))
		replace[target] = copied
		return os.WriteFile(copied, []byte(source), 0o600)
	}
	if err := add(filepath.Join(internal, "growth", "work", "work.go"), workSource); err != nil {
		return "", err
	}
	if err := add(filepath.Join(internal, "growth", "enable_test.go"), enableSource); err != nil {
		return "", err
	}
	err = eachSource(internal, func(path string, source []byte, fset *token.FileSet, file *ast.File) error {
		return add(path, instrument(source, fset, file))
	})
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(dir, "overlay.json")
	return overlay, os.WriteFile(overlay, data, 0o600)
}

// eachSource parses every non-test Go file under root.
func eachSource(root string, fn func(path string, source []byte, fset *token.FileSet, file *ast.File) error) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, source, parser.ParseComments)
		if err != nil {
			return err
		}
		return fn(path, source, fset, file)
	})
}

// instrument inserts the counting calls. Function literals are not counted
// themselves, because the closure of a binary search would add a log factor.
func instrument(source []byte, fset *token.FileSet, file *ast.File) string {
	type insertion struct {
		at   int
		text string
	}
	var inserts []insertion
	insert := func(pos token.Pos, text string) {
		inserts = append(inserts, insertion{fset.Position(pos).Offset, text})
	}
	insert(file.Name.End(), `;import growthwork "`+module+`/internal/growth/work"`)
	count := func(body *ast.BlockStmt) {
		if body != nil {
			insert(body.Lbrace+1, "growthwork.Steps.Add(1);")
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			count(node.Body)
		case *ast.ForStmt:
			count(node.Body)
		case *ast.RangeStmt:
			count(node.Body)
		case *ast.CallExpr:
			if file.Name.Name == "syntax" && isIndexedChild(node) {
				insert(node.Args[0].Pos(), "growthwork.Index(")
				insert(node.Args[0].End(), ")")
			}
		}
		return true
	})
	sort.SliceStable(inserts, func(i, j int) bool { return inserts[i].at < inserts[j].at })
	var out strings.Builder
	last := 0
	for _, in := range inserts {
		out.Write(source[last:in.at])
		out.WriteString(in.text)
		last = in.at
	}
	out.Write(source[last:])
	out.WriteString("\nvar _ = growthwork.Index\n")
	return out.String()
}

func isIndexedChild(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && len(call.Args) == 1 && (selector.Sel.Name == "Child" || selector.Sel.Name == "NamedChild")
}

// TestTreeNavigationStaysInChildren keeps the two quadratic tree-sitter calls out
// of new code: an indexed child fetch counts siblings from the first one, and a
// parent lookup descends from the root. Only package syntax can reach the
// tree-sitter nodes that have them.
func TestTreeNavigationStaysInChildren(t *testing.T) {
	const treeSitter = `"github.com/smacker/go-tree-sitter"`
	err := eachSource("..", func(path string, _ []byte, fset *token.FileSet, file *ast.File) error {
		for _, spec := range file.Imports {
			if spec.Path.Value == treeSitter && file.Name.Name != "syntax" {
				t.Errorf("%s imports tree-sitter; use package syntax", path)
			}
		}
		if file.Name.Name != "syntax" {
			return nil
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "children" {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if isIndexedChild(call) {
					t.Errorf("%s fetches a child by index; use Node.children", fset.Position(call.Pos()))
				}
				if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "Parent" {
					if owner, ok := fn.X.(*ast.SelectorExpr); ok && owner.Sel.Name == "node" {
						t.Errorf("%s asks tree-sitter for a parent; use Node.Parent", fset.Position(call.Pos()))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
