package archtest

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// These rules find on every system what else fails only on Windows or macOS. Test
// files count too: most of the failures were in tests.

// TestFileURIsGoThroughVFS keeps code from cutting "file://" off a URI or putting
// it before a path. A Windows path has a drive letter after the third slash, and
// a URI escapes spaces, so only vfs.URIToPath and vfs.PathToURI are right.
func TestFileURIsGoThroughVFS(t *testing.T) {
	eachGoFile(t, "../..", func(rel string, fset *token.FileSet, file *ast.File) {
		if strings.HasPrefix(rel, "internal/vfs/") {
			return
		}
		for _, pos := range fileURICuts(file) {
			t.Errorf("%s:%d handles \"file://\" by hand; use vfs.URIToPath or vfs.PathToURI", rel, fset.Position(pos).Line)
		}
	})
}

func fileURICuts(file *ast.File) (found []token.Pos) {
	// The calls that take a prefix off a text or need its length to do so.
	cutters := map[string]bool{"TrimPrefix": true, "CutPrefix": true, "TrimLeft": true, "Replace": true, "ReplaceAll": true, "Cut": true, "len": true}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			name := ""
			switch fun := node.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			for _, arg := range node.Args {
				if cutters[name] && isFileScheme(arg) {
					found = append(found, node.Pos())
				}
			}
		case *ast.BinaryExpr:
			if node.Op == token.ADD && isFileScheme(node.X) {
				found = append(found, node.Pos())
			}
		}
		return true
	})
	return found
}

func isFileScheme(expr ast.Expr) bool {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	text, err := strconv.Unquote(literal.Value)
	return err == nil && (text == "file://" || text == "file:///")
}

func TestFileURICuts(t *testing.T) {
	for source, want := range map[string]int{
		`strings.TrimPrefix(uri, "file://")`:  1,
		`strings.CutPrefix(uri, "file:///")`:  1,
		`uri[len("file://"):]`:                1,
		`"file://" + path`:                    1,
		`strings.HasPrefix(uri, "file://")`:   0,
		`strings.TrimPrefix(uri, "https://")`: 0,
		`open("file:///tmp/a.nix")`:           0,
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "a.go", "package a\nvar _ = "+source, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(fileURICuts(file)); got != want {
			t.Errorf("%s: %d findings, want %d", source, got, want)
		}
	}
}

// systems are the ones CI runs the tests on.
var systems = []string{"linux", "darwin", "windows"}

// TestSyscallsExistOnEverySystem looks up each use of package syscall in the
// sources of that package for every system the file is built on. So a Unix-only
// name needs a file with a build tag or a system in its name.
func TestSyscallsExistOnEverySystem(t *testing.T) {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(strings.TrimSpace(string(goroot)), "src", "syscall")
	names := map[string]map[string]bool{}
	for _, system := range systems {
		names[system] = declared(t, contextFor(system), dir)
	}
	uses := 0
	eachGoFile(t, "../..", func(rel string, fset *token.FileSet, file *ast.File) {
		source := filepath.Join("../..", filepath.FromSlash(rel))
		for _, system := range systems {
			built, err := contextFor(system).MatchFile(filepath.Split(source))
			if err != nil {
				t.Fatal(err)
			}
			if !built {
				continue
			}
			for _, use := range syscallUses(file) {
				uses++
				if !names[system][use.name] {
					t.Errorf("%s:%d uses %s, which %s does not have; move it to a file with a build tag",
						rel, fset.Position(use.pos).Line, use.name, system)
				}
			}
		}
	})
	if uses == 0 {
		t.Error("no use of syscall was found, so the test looks in the wrong place")
	}
}

func contextFor(system string) *build.Context {
	context := build.Default
	context.GOOS, context.GOARCH, context.CgoEnabled = system, "amd64", true
	return &context
}

// declared returns the package-level names of dir as built with context.
func declared(t *testing.T, context *build.Context, dir string) map[string]bool {
	t.Helper()
	pkg, err := context.ImportDir(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, name := range pkg.GoFiles {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					names[decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						names[spec.Name.Name] = true
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							names[name.Name] = true
						}
					}
				}
			}
		}
	}
	return names
}

type use struct {
	name string
	pos  token.Pos
}

// syscallUses lists the names file takes from package syscall. A name from
// golang.org/x/sys/unix keeps its package, so that no system is said to have it.
func syscallUses(file *ast.File) (uses []use) {
	local := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		prefix := map[string]string{"syscall": "", "golang.org/x/sys/unix": "unix."}
		if at, ok := prefix[path]; ok {
			name := filepath.Base(path)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			local[name] = at
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if pkg, ok := selector.X.(*ast.Ident); ok {
				if prefix, ok := local[pkg.Name]; ok {
					uses = append(uses, use{prefix + selector.Sel.Name, selector.Pos()})
				}
			}
		}
		return true
	})
	return uses
}

// eachGoFile calls visit for every Go file under root/cmd and root/internal, with
// its path from root in slashes.
func eachGoFile(t *testing.T, root string, visit func(rel string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	files := 0
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			files++
			visit(filepath.ToSlash(rel), fset, file)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Fatalf("only %d Go files found, so the walk missed some", files)
	}
}
