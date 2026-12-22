package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The data of the root flake is wrong for a file of another flake. So a feature asks
// optionsFor or packagesFor, and only these files take data from a store.
var readsStores = []string{"datasets.go", "flakeof.go"}

func TestFeaturesAskForTheirOwnFlake(t *testing.T) {
	files, err := filepath.Glob("../server/*.go")
	if err != nil || len(files) < 10 {
		t.Fatalf("found %d files, %v", len(files), err)
	}
	seen := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if !readsStore(n) {
				return true
			}
			seen++
			if !slices.Contains(readsStores, filepath.Base(name)) {
				t.Errorf("%s reads the root's data: use optionsFor or packagesFor", set.Position(n.Pos()))
			}
			return true
		})
	}
	if seen == 0 {
		t.Error("no store is read anywhere, so this test looks for the wrong names")
	}
}

// readsStore reports whether n is x.options.Snapshot, x.packages.Loaded or the like.
func readsStore(n ast.Node) bool {
	method, ok := n.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Snapshot" && method.Sel.Name != "Loaded" {
		return false
	}
	store, ok := method.X.(*ast.SelectorExpr)
	return ok && (store.Sel.Name == "options" || store.Sel.Name == "packages")
}
