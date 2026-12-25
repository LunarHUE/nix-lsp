package gotests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

func TestIsName(t *testing.T) {
	for name, want := range map[string]bool{
		"TestX": true, "Test_x": true, "Test1": true, "TestÉ": true, "FuzzX": true, "BenchmarkX": true, "ExampleX": true,
		"ExampleX_y": true, "Test": false, "Testing": false, "Example": false, "Examples": false, "testX": false, "Testé": false,
		"TestX-y": false, "TestX/y": false, "TestX ": false, "": false, "MyTestX": false, "TestMain": false, "TestMainX": true,
	} {
		if got := IsName(name); got != want {
			t.Errorf("IsName(%q) = %v", name, got)
		}
	}
}

func TestScan(t *testing.T) {
	const src = "package a\n" +
		"func TestA(t *testing.T) {}\n" +
		"/* \nfunc TestComment(t *testing.T) {}\n*/\n" +
		"// func TestLine(t *testing.T) {}\n" +
		"var s = `\nfunc TestRaw(t *testing.T) {}\n`\n" +
		"var q, r, u = \"`\", '`', '\\''\n" +
		"var v = \"\\\"`\"\n" +
		"func FuzzB(f *testing.F) {}\n" +
		"/* x */ func  BenchmarkC (b *testing.B) {}\n" +
		"\tfunc ExampleD() {}\r\n" +
		"func helper() { x := func() {}; TestNo(x) }\n" +
		"func Testing(t *testing.T) {}\n" +
		"func (s *Suite) TestMethod() {}\n" +
		"func TestLast(t *testing.T) {}"
	var got []string
	funcs, ok := scan([]byte(src))
	for _, f := range funcs {
		name := f.Name
		if f.Method {
			name = "." + name
		}
		got = append(got, name)
		if !strings.HasPrefix(src[f.Offset:], f.Name) {
			t.Errorf("%s is not at %d", f.Name, f.Offset)
		}
	}
	if want := []string{"TestA", "FuzzB", "BenchmarkC", "ExampleD", ".TestMethod", "TestLast"}; !ok || !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestScanLimit(t *testing.T) {
	if _, ok := scan([]byte(strings.Repeat("func TestA()\n", maxNames+1))); ok {
		t.Error("a file with too many names counts as read")
	}
}

// FuzzScan compares the scanner to the parser on what the parser accepts.
func FuzzScan(f *testing.F) {
	for _, src := range []string{
		"package a\nfunc TestA(t *testing.T) {}\n", "package a\nvar x = '`'\nfunc TestA() {}", "package a\n/*\nfunc TestB() {}*/ func TestA() {}",
		"package a\nfunc (s S) TestA() {}", "package a\nfunc (", "func", "func TestA", "/*", "`", "'\\", "\"\\", "package a\nfunc /* c */ TestA() {}",
	} {
		f.Add([]byte(src))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		funcs, _ := scan(src)
		for _, f := range funcs {
			if !strings.HasPrefix(string(src[f.Offset:]), f.Name) || !IsName(f.Name) {
				t.Fatalf("%q is not a name at %d", f.Name, f.Offset)
			}
			describe(src, f.Offset)
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, "a_test.go", src, parser.SkipObjectResolution)
		if err != nil {
			return
		}
		for _, d := range file.Decls {
			// Only a function that starts its line counts, as gofmt has it.
			if d, ok := d.(*ast.FuncDecl); ok && IsName(d.Name.Name) && startsLine(src, files.PositionFor(d.Pos(), false).Offset) {
				at := files.PositionFor(d.Name.Pos(), false).Offset
				if strings.TrimLeft(string(src[at-1:at]), " \t") == "" && d.Recv == nil && string(src[at-5:at]) == "func " &&
					!slices.ContainsFunc(funcs, func(f Func) bool { return f.Offset == at }) {
					t.Fatalf("missing %s at %d in %q", d.Name.Name, at, src)
				}
			}
		}
	})
}

func startsLine(src []byte, at int) bool {
	line := src[strings.LastIndexByte(string(src[:at]), '\n')+1 : at]
	return len(line) == 0
}

func TestDescribe(t *testing.T) {
	const src = "package a\n\nvar x int\n// TestA tests a.\n//\n//go:noinline\n// It is long.\nfunc TestA(t *testing.T) {\n}\n/*\nTestB is b.\n*/\nfunc TestB(t *testing.T) { x() }\n\n// far\n\nfunc TestC(\n\tt *testing.T,\n) {}\n"
	for name, want := range map[string]string{
		"TestA": "// TestA tests a.\n//\n// It is long.\nfunc TestA(t *testing.T)",
		"TestB": "/*\nTestB is b.\n*/\nfunc TestB(t *testing.T)",
		"TestC": "func TestC(",
	} {
		if got := describe([]byte(src), strings.Index(src, name+"(")); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
