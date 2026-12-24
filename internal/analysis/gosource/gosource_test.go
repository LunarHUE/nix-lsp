package gosource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/edit"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// memory is a Disk below top that counts what is read.
type memory struct {
	files fstest.MapFS
	top   string
	reads int
}

func (m *memory) name(p string) string {
	rel, err := filepath.Rel(m.top, p)
	if err != nil {
		return ".."
	}
	return filepath.ToSlash(rel)
}

func (m *memory) ReadDir(dir string) ([]fs.DirEntry, error) { return m.files.ReadDir(m.name(dir)) }
func (m *memory) Stat(p string) (fs.FileInfo, error)        { return m.files.Stat(m.name(p)) }
func (m *memory) ReadFile(p string) ([]byte, error) {
	m.reads++
	return m.files.ReadFile(m.name(p))
}

var top = filepath.FromSlash("/w/repo")

func newMemory(files map[string]string) *memory {
	m := &memory{files: fstest.MapFS{}, top: top}
	for name, text := range files {
		m.files[name] = &fstest.MapFile{Data: []byte(text), ModTime: time.Unix(1000, 0)}
	}
	return m
}

// goTree is a module whose command needs client, which needs outbound, which needs
// detach.
func goTree(more map[string]string) map[string]string {
	files := map[string]string{
		"go.mod":                         "module example.com/m\n\ngo 1.25\n",
		"go.sum":                         "",
		"tools/x/main.go":                "package main\n\nimport _ \"example.com/m/tools/x/internal/client\"\n",
		"tools/x/internal/client/c.go":   "package client\n\nimport (\n\t\"fmt\"\n\t_ \"example.com/m/go-packages/outbound\"\n\t_ \"example.com/other/z\"\n)\n",
		"tools/x/README.md":              "",
		"go-packages/outbound/o.go":      "package outbound\n",
		"go-packages/outbound/o_test.go": "package outbound\n\nimport _ \"example.com/m/go-packages/testenv\"\n",
		"go-packages/testenv/t.go":       "package testenv\n",
		"go-packages/detach/d.go":        "package detach\n",
		"go-packages/passkey/p.go":       "package passkey\n",
	}
	for name, text := range more {
		if text == "gone" {
			delete(files, name)
		} else {
			files[name] = text
		}
	}
	return files
}

const goFiles = `goFiles = name: lib.fileset.fileFilter
    (file: !(file.hasExt "nix" || file.hasExt "md" || lib.hasSuffix "_test.go" file.name))
    (workspaceRoot + "/go-packages/${name}");`

// build is the usual shape of a package file, with entries in the list.
func build(entries string) string {
	return `{ lib, buildGoModule, workspaceRoot }:
let
  ` + goFiles + `
in
buildGoModule (finalAttrs: {
  pname = "x";
  src = lib.fileset.toSource {
    root = workspaceRoot;
    fileset = lib.fileset.unions [
` + entries + `    ];
  };
  subPackages = [ "tools/x" ];
})
`
}

const usual = `      (workspaceRoot + "/go.mod")
      (workspaceRoot + "/go.sum")
      (goFiles "detach")
      (goFiles "passkey")
      (workspaceRoot + "/tools/x")
`

const outbound = "the source leaves out go-packages/outbound, which tools/x/internal/client imports; the build will not find it"

func check(t *testing.T, src string, files map[string]string) []string {
	t.Helper()
	var messages []string
	for _, f := range findings(t, src, newMemory(files), Project{Root: top}) {
		messages = append(messages, f.Message)
	}
	return messages
}

type found struct{ Message, Title, At, Fixed string }

func findings(t *testing.T, src string, disk Disk, project Project) []found {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Root().HasError() {
		t.Fatalf("the test has a syntax error:\n%s", src)
	}
	got, err := Check(context.Background(), tree, scopes.Analyze(tree), filepath.Join(top, "tools", "x", "package.nix"), project, &Cache{Disk: disk})
	if err != nil {
		t.Fatal(err)
	}
	var out []found
	for _, f := range got {
		if f.Code != CodeSourceMissingPackage || f.Severity != syntax.SeverityWarning {
			t.Errorf("finding %+v has the wrong code or severity", f)
		}
		one := found{Message: f.Message, Title: f.Title, At: src[tree.OffsetAt(f.Range.Start):tree.OffsetAt(f.Range.End)]}
		if len(f.Edits) > 0 {
			if !edit.Check(context.Background(), []byte(src), f.Edits) {
				t.Errorf("the edit for %q breaks the file", f.Message)
			}
			fixed, _ := edit.Apply([]byte(src), f.Edits)
			one.Fixed = string(fixed)
		}
		out = append(out, one)
	}
	return out
}

func expect(t *testing.T, name, src string, files map[string]string, want ...string) {
	t.Helper()
	if got := check(t, src, files); !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q\n%s", name, got, want, src)
	}
}

func TestMissingPackage(t *testing.T) {
	got := findings(t, build(usual), newMemory(goTree(nil)), Project{Root: top})
	if len(got) != 1 || got[0].Message != outbound {
		t.Fatalf("got %+v, want one finding: %s", got, outbound)
	}
	if got[0].At != "lib.fileset.unions [" {
		t.Errorf("the finding is at %q", got[0].At)
	}
	if want := build(strings.Replace(usual, `(goFiles "passkey")`, "(goFiles \"outbound\")\n      (goFiles \"passkey\")", 1)); got[0].Fixed != want {
		t.Errorf("the fix gives\n%s\nwant\n%s", got[0].Fixed, want)
	}
	if got[0].Title != "Add go-packages/outbound to the source" {
		t.Errorf("title = %q", got[0].Title)
	}
	expect(t, "after the fix", got[0].Fixed, goTree(nil))
}

// TestShapes writes the same source in other ways. Each leaves out outbound, and with
// it none does.
func TestShapes(t *testing.T) {
	const set = `src = lib.fileset.toSource { root = workspaceRoot; fileset = FILES; }; subPackages = [ "tools/x" ];`
	const base = `(workspaceRoot + "/go.mod") (workspaceRoot + "/tools/x")`
	for name, src := range map[string]string{
		"plain set":           `{ lib, buildGoModule, workspaceRoot }: buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions [ `+base+` MORE ]`, 1) + ` }`,
		"inherited fileset":   `{ lib, buildGoModule, workspaceRoot }: let fileset = lib.fileset.unions [ ` + base + ` MORE ]; in buildGoModule (finalAttrs: { src = lib.fileset.toSource { root = workspaceRoot; inherit fileset; }; subPackages = [ "tools/x" ]; })`,
		"local source":        `{ lib, buildGoModule, workspaceRoot }: let src = lib.fileset.toSource { root = workspaceRoot; fileset = lib.fileset.unions [ ` + base + ` MORE ]; }; in buildGoModule { inherit src; subPackages = [ "./tools/x" ]; }`,
		"local arguments":     `{ lib, buildGoModule, workspaceRoot }: let args = { root = workspaceRoot; fileset = lib.fileset.unions [ ` + base + ` MORE ]; }; in buildGoModule { src = lib.fileset.toSource args; subPackages = [ "tools/x" ]; }`,
		"inherited functions": `{ lib, buildGoModule, workspaceRoot }: let inherit (lib.fileset) toSource unions; in buildGoModule { src = toSource { root = workspaceRoot; fileset = unions [ ` + base + ` MORE ]; }; subPackages = [ "tools/x" ]; }`,
		"alias of lib":        `{ lib, buildGoModule, workspaceRoot }: let fs = lib.fileset; in buildGoModule { src = fs.toSource { root = workspaceRoot; fileset = fs.unions [ ` + base + ` MORE ]; }; subPackages = [ "tools/x" ]; }`,
		"concatenated lists":  `{ lib, buildGoModule, workspaceRoot }: let more = [ MORE ]; in buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions ([ `+base+` ] ++ more)`, 1) + ` }`,
		"union":               `{ lib, buildGoModule, workspaceRoot }: buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.union (lib.fileset.unions [ `+base+` ]) (lib.fileset.unions [ MORE ])`, 1) + ` }`,
		"maybe missing":       `{ lib, buildGoModule, workspaceRoot }: buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions [ `+base+` (lib.fileset.maybeMissing (workspaceRoot + "/nothing")) MORE ]`, 1) + ` }`,
		"difference":          `{ lib, buildGoModule, workspaceRoot }: buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions [ `+base+` (lib.fileset.difference (workspaceRoot + "/go-packages/detach") (workspaceRoot + "/go-packages/detach/d.go")) MORE ]`, 1) + ` }`,
		"path literals":       `{ lib, buildGoModule, workspaceRoot }: buildGoModule { src = lib.fileset.toSource { root = ../..; fileset = lib.fileset.unions [ ../../go.mod ./main.go ./internal (lib.fileset.unions [ MORE ]) ]; }; subPackages = [ "tools/x" ]; }`,
		"local root":          `{ lib, buildGoModule, ... }: let workspaceRoot = ./../..; in buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions [ `+base+` MORE ]`, 1) + ` }`,
		"function of a path":  `{ lib, buildGoModule, workspaceRoot }: let only = dir: lib.fileset.fileFilter (f: f.hasExt "go") dir; in buildGoModule { ` + strings.Replace(set, "FILES", `lib.fileset.unions [ (workspaceRoot + "/go.mod") (only (workspaceRoot + "/tools/x")) MORE ]`, 1) + ` }`,
		"other attributes":    `{ lib, buildGoModule, workspaceRoot }: buildGoModule { tags = [ "netgo" ]; env.CGO_ENABLED = 0; env.FOO = "1"; postInstall = "x"; ` + strings.Replace(set, "FILES", `lib.fileset.unions [ `+base+` MORE ]`, 1) + ` }`,
	} {
		t.Run(name, func(t *testing.T) {
			entry := `(workspaceRoot + "/go-packages/outbound")`
			if name == "path literals" {
				entry = `../../go-packages/outbound`
			}
			expect(t, "without", strings.Replace(src, "MORE", "", 1), goTree(nil), outbound)
			expect(t, "with", strings.Replace(src, "MORE", entry, 1), goTree(nil))
		})
	}
}

// TestUnknown replaces one part with something the file does not tell. No build with
// such a part may have a warning.
func TestUnknown(t *testing.T) {
	src := build(usual)
	for name, change := range map[string][2]string{
		"unknown function":         {`(goFiles "detach")`, `(mystery "detach")`},
		"unknown lib function":     {`(goFiles "detach")`, `(lib.fileset.gitTracked workspaceRoot)`},
		"unknown name":             {`(goFiles "detach")`, `detach`},
		"unknown attribute":        {`(goFiles "detach")`, `cfg.detach`},
		"unknown argument":         {`(goFiles "detach")`, `(goFiles pname)`},
		"unknown string":           {`"/go.sum"`, `"/${pname}"`},
		"another parameter":        {`(workspaceRoot + "/go.sum")`, `(otherRoot + "/go.sum")`},
		"no slash":                 {`"/go.sum"`, `"go.sum"`},
		"parent":                   {`"/go.sum"`, `"/../go.sum"`},
		"conditional entry":        {`(goFiles "detach")`, `(if doCheck then goFiles "detach" else goFiles "passkey")`},
		"computed list":            {"fileset.unions [", "fileset.unions (map goFiles names ++ ["},
		"optional list":            {"fileset.unions [", "fileset.unions (lib.optionals x [ (goFiles \"outbound\") ] ++ ["},
		"unknown part of a union":  {"lib.fileset.unions [", "lib.fileset.union extra (lib.fileset.unions ["},
		"unknown excluded files":   {`(goFiles "detach")`, `(lib.fileset.difference (goFiles "detach") extra)`},
		"no go.mod in the list":    {`(workspaceRoot + "/go.mod")`, ``},
		"listed path is gone":      {`"/go.sum"`, `"/go.work"`},
		"root is another name":     {`root = workspaceRoot`, `root = otherRoot`},
		"root is computed":         {`root = workspaceRoot`, `root = workspaceRoot + "/tools"`},
		"root is a call":           {`root = workspaceRoot`, `root = f workspaceRoot`},
		"modRoot":                  {`pname = "x";`, `modRoot = "tools";`},
		"sourceRoot":               {`pname = "x";`, `sourceRoot = "source/tools";`},
		"files added by a hook":    {`pname = "x";`, `postPatch = "cp -r ${gen} go-packages/outbound";`},
		"another system":           {`pname = "x";`, `env.GOOS = "windows";`},
		"unknown tags":             {`pname = "x";`, `tags = extraTags;`},
		"unknown environment":      {`pname = "x";`, `env = common;`},
		"tags in GOFLAGS":          {`pname = "x";`, `GOFLAGS = [ "-tags=foo" ];`},
		"computed attribute":       {`pname = "x";`, `${attr} = "x";`},
		"merged with another set":  {"buildGoModule (finalAttrs: {", "buildGoModule (finalAttrs: common // {"},
		"computed subPackages":     {`subPackages = [ "tools/x" ]`, `subPackages = [ "tools/${pname}" ]`},
		"subPackages of a name":    {`subPackages = [ "tools/x" ]`, `subPackages = commands`},
		"subPackages wildcard":     {`subPackages = [ "tools/x" ]`, `subPackages = [ "tools/..." ]`},
		"no subPackages":           {`subPackages = [ "tools/x" ]`, `sub = [ "tools/x" ]`},
		"missing subPackage":       {`subPackages = [ "tools/x" ]`, `subPackages = [ "tools/y" ]`},
		"conditional src":          {`src = lib.fileset.toSource {`, `src = lib.optionalAttrs true {`},
		"src of another function":  {`src = lib.fileset.toSource {`, `src = lib.cleanSourceWith {`},
		"a function of two values": {`goFiles = name:`, `goFiles = name: other:`},
		"a function calls itself":  {`goFiles = name: lib`, `goFiles = name: goFiles name; old = name: lib`},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(src, change[0]) {
				t.Fatalf("the source has no %s", change[0])
			}
			changed := strings.Replace(src, change[0], change[1], 1)
			if strings.HasSuffix(change[1], "([") || strings.Contains(change[1], "++ [") || strings.Contains(change[1], "(lib.fileset.unions [") {
				changed = strings.Replace(changed, "    ];\n", "    ]);\n", 1)
			}
			expect(t, name, changed, goTree(nil))
		})
	}
}

func TestImports(t *testing.T) {
	const client = "tools/x/internal/client/c.go"
	importing := func(header, dir string) string {
		return header + "package client\n\nimport _ \"example.com/m/" + dir + "\"\n"
	}
	src := build(usual)
	for name, tc := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"only a test imports it":       {map[string]string{client: "package client\n", "tools/x/internal/client/c_test.go": importing("", "go-packages/outbound")}, nil},
		"only windows imports it":      {map[string]string{client: "package client\n", "tools/x/internal/client/w.go": importing("//go:build windows\n\n", "go-packages/outbound")}, nil},
		"only a windows file name":     {map[string]string{client: "package client\n", "tools/x/internal/client/c_windows.go": importing("", "go-packages/outbound")}, nil},
		"only one architecture":        {map[string]string{client: "package client\n", "tools/x/internal/client/c_arm64.go": importing("", "go-packages/outbound")}, nil},
		"both architectures":           {map[string]string{client: "package client\n", "tools/x/internal/client/c_arm64.go": importing("", "go-packages/outbound"), "tools/x/internal/client/c_amd64.go": importing("", "go-packages/outbound")}, []string{outbound}},
		"with cgo":                     {map[string]string{client: importing("//go:build cgo\n\n", "go-packages/outbound")}, []string{outbound}},
		"with an unset tag":            {map[string]string{client: importing("//go:build special\n\n", "go-packages/outbound")}, nil},
		"ignored file":                 {map[string]string{client: importing("//go:build ignore\n\n", "go-packages/outbound")}, nil},
		"no such directory":            {map[string]string{client: importing("", "go-packages/nothing")}, nil},
		"no Go files":                  {map[string]string{"go-packages/outbound/o.go": "gone", "go-packages/outbound/o_test.go": "gone", "go-packages/outbound/README.md": ""}, nil},
		"only test files":              {map[string]string{"go-packages/outbound/o.go": "gone"}, nil},
		"only windows files":           {map[string]string{"go-packages/outbound/o.go": "//go:build windows\n\npackage outbound\n"}, nil},
		"nested module":                {map[string]string{"go-packages/outbound/go.mod": "module example.com/m/go-packages/outbound\n"}, nil},
		"inside a nested module":       {map[string]string{"go-packages/go.mod": "module example.com/m/go-packages\n"}, nil},
		"another module with the path": {map[string]string{"go.mod": "module example.com/m\n\nrequire example.com/m/go-packages v1.0.0\n"}, nil},
		"module of another name":       {map[string]string{"go.mod": "module example.com/n\n"}, nil},
		"module without a name":        {map[string]string{"go.mod": "go 1.25\n"}, nil},
		"quoted module name":           {map[string]string{"go.mod": "// hello\nmodule \"example.com/m\" // main\n"}, []string{outbound}},
		"vendor directory":             {map[string]string{client: importing("", "vendor/z"), "vendor/z/z.go": "package z\n"}, nil},
		"directory Go skips":           {map[string]string{client: importing("", "_gen/z"), "_gen/z/z.go": "package z\n"}, nil},
		"similar module name":          {map[string]string{client: "package client\n\nimport _ \"example.com/mm/go-packages/outbound\"\n"}, nil},
		"a file that does not parse":   {map[string]string{client: "package client\n\nimport (\n"}, nil},
		"first importer":               {map[string]string{"tools/x/aaa/a.go": importing("", "go-packages/outbound"), "tools/x/main.go": "package main\n\nimport (\n\t_ \"example.com/m/tools/x/internal/client\"\n\t_ \"example.com/m/tools/x/aaa\"\n)\n"}, []string{strings.Replace(outbound, "tools/x/internal/client", "tools/x/aaa", 1)}},
		"what it needs in turn": {map[string]string{"go-packages/outbound/o.go": importing("", "go-packages/testenv")},
			[]string{outbound, "the source leaves out go-packages/testenv, which go-packages/outbound imports; the build will not find it"}},
		"imports in a circle": {map[string]string{"go-packages/outbound/o.go": importing("", "tools/x/internal/client")}, []string{outbound}},
	} {
		expect(t, name, src, goTree(tc.files), tc.want...)
	}
}

// TestPartOfADirectory covers a directory of which the source has some files.
func TestPartOfADirectory(t *testing.T) {
	entries := strings.Replace(usual, `(workspaceRoot + "/tools/x")`, `(workspaceRoot + "/tools/x/main.go")
      (workspaceRoot + "/tools/x/internal/client/c.go")`, 1)
	expect(t, "files by name", build(entries), goTree(nil), outbound)
	// The source leaves out the file that has the import.
	expect(t, "importing file left out", build(entries), goTree(map[string]string{
		"tools/x/internal/client/c.go": "package client\n",
		"tools/x/internal/client/d.go": "package client\n\nimport _ \"example.com/m/go-packages/outbound\"\n",
	}))
	expect(t, "one file of the package", build(entries+"      (workspaceRoot + \"/go-packages/outbound/o.go\")\n"), goTree(map[string]string{"go-packages/outbound/p.go": "package outbound\n"}))
	expect(t, "only its test", build(entries+"      (workspaceRoot + \"/go-packages/outbound/o_test.go\")\n"), goTree(nil), outbound)
	expect(t, "the package itself does not parse", build(entries+"      (workspaceRoot + \"/go-packages/outbound/o.go\")\n"),
		goTree(map[string]string{"go-packages/outbound/o.go": "package", "go-packages/outbound/p.go": "package outbound\n"}))
}

func TestFilters(t *testing.T) {
	files := goTree(map[string]string{"tools/x/internal/client/debug.go": "package client\n\nimport _ \"example.com/m/go-packages/testenv\"\n"})
	const debug = "the source leaves out go-packages/testenv, which tools/x/internal/client imports; the build will not find it"
	for filter, want := range map[string][]string{
		`file: true`:             {outbound, debug},
		`file: file.hasExt "go"`: {outbound, debug},
		`file: file.type == "regular" && lib.hasSuffix ".go" file.name`: {outbound, debug},
		`file: file.name != "debug.go"`:                                 {outbound},
		`file: !lib.strings.hasPrefix "deb" file.name`:                  {outbound},
		`file: !(lib.hasInfix "ebu" file.name)`:                         {outbound},
		// It may drop the files with the imports, so nothing is certain.
		`file: keep file.name`:                                  nil,
		`{ name, ... }: name != "debug.go"`:                     nil,
		`file: file.hasExt "go" && keep file`:                   nil,
		`file: file ? name`:                                     nil,
		`file: (file.name or "debug.go") == "x"`:                nil,
		`file: let file = { name = "x"; }; in file.name == "x"`: nil,
	} {
		entries := strings.Replace(usual, `(workspaceRoot + "/tools/x")`, `(lib.fileset.fileFilter (`+filter+`) (workspaceRoot + "/tools/x"))`, 1)
		expect(t, filter, build(entries), files, want...)
	}
	// The files are there, whatever the filter says.
	entries := usual + "      (lib.fileset.fileFilter keep (workspaceRoot + \"/go-packages/outbound\"))\n"
	expect(t, "unknown filter on the package", build(entries), goTree(nil))
	entries = usual + "      (lib.fileset.fileFilter (f: f.hasExt \"md\") (workspaceRoot + \"/go-packages/outbound\"))\n"
	expect(t, "filter without Go files", build(entries), goTree(nil), outbound)
}

func TestTagsOfTheBuild(t *testing.T) {
	files := goTree(map[string]string{"tools/x/internal/client/c.go": "//go:build special\n\npackage client\n\nimport _ \"example.com/m/go-packages/outbound\"\n"})
	expect(t, "without the tag", build(usual), files)
	expect(t, "with the tag", strings.Replace(build(usual), `pname = "x";`, `tags = [ "special" ];`, 1), files, outbound)
	cgo := goTree(map[string]string{"tools/x/internal/client/c.go": "package client\n\nimport \"C\"\nimport _ \"example.com/m/go-packages/outbound\"\n"})
	expect(t, "cgo", build(usual), cgo, outbound)
	expect(t, "cgo is off", strings.Replace(build(usual), `pname = "x";`, `env.CGO_ENABLED = 0;`, 1), cgo)
	expect(t, "cgo is off, the old way", strings.Replace(build(usual), `pname = "x";`, `CGO_ENABLED = 0;`, 1), cgo)
}

func TestRoot(t *testing.T) {
	src := build(usual)
	in := func(dir string) map[string]string {
		files := map[string]string{}
		for name, text := range goTree(nil) {
			files[path.Join(dir, name)] = text
		}
		return files
	}
	// The directory with the go.mod is above the project.
	if got := findings(t, src, newMemory(goTree(nil)), Project{Root: filepath.Join(top, "tools")}); got != nil {
		t.Errorf("above the project: %+v", got)
	}
	if got := findings(t, src, newMemory(goTree(nil)), Project{}); got != nil {
		t.Errorf("without a project: %+v", got)
	}
	// A go.mod nearer to the file, where the listed paths do not exist.
	expect(t, "nearer go.mod", src, goTree(map[string]string{"tools/go.mod": "module other\n"}))
	// Two directories fit, and only the caller knows which one it passes.
	both := in("tools")
	maps.Copy(both, goTree(nil))
	expect(t, "two candidates", src, both)
	// The caller may pass any directory that has the paths, but none does.
	expect(t, "no candidate", src, goTree(map[string]string{"go.mod": "gone"}))
}

func TestIgnoredDirectory(t *testing.T) {
	var asked []string
	project := Project{Root: top, Ignored: func(_ context.Context, dir string) bool {
		asked = append(asked, dir)
		return true
	}}
	if got := findings(t, build(usual), newMemory(goTree(nil)), project); got != nil {
		t.Errorf("got %+v for a directory that git ignores", got)
	}
	if want := []string{filepath.Join(top, "go-packages", "outbound")}; !slices.Equal(asked, want) {
		t.Errorf("asked about %q, want %q", asked, want)
	}
}

func TestFix(t *testing.T) {
	const missing = "\n      (workspaceRoot + \"/go-packages/outbound\")"
	for name, tc := range map[string]struct{ entries, old, new string }{
		"after a comment on the line": {
			strings.Replace(usual, `(goFiles "detach")`, `(goFiles "detach") # runs it`, 1),
			`(goFiles "detach") # runs it`, "(goFiles \"detach\") # runs it\n      (goFiles \"outbound\")"},
		"comment above the next": {
			strings.Replace(usual, `(goFiles "passkey")`, "# for the login\n      (goFiles \"passkey\")", 1),
			`(goFiles "detach")`, "(goFiles \"detach\")\n      (goFiles \"outbound\")"},
		"first": {
			strings.Replace(usual, `(goFiles "detach")`, "", 1),
			`      (goFiles "passkey")`, "      (goFiles \"outbound\")\n      (goFiles \"passkey\")"},
		"first, below a comment": {
			strings.Replace(usual, `(goFiles "detach")`, "# for the login", 1),
			`      # for the login`, "      (goFiles \"outbound\")\n      # for the login"},
		"last": {
			strings.Replace(usual, `(goFiles "passkey")`, "", 1),
			`(goFiles "detach")`, "(goFiles \"detach\")\n      (goFiles \"outbound\")"},
		"not sorted": {
			strings.Replace(strings.Replace(usual, "detach", "z", 1), "passkey", "detach", 1),
			`(goFiles "detach")`, "(goFiles \"detach\")\n      (goFiles \"outbound\")"},
		"no calls": {
			"      (workspaceRoot + \"/go.mod\")\n      (workspaceRoot + \"/tools/x\") # all\n",
			`(workspaceRoot + "/tools/x") # all`, `(workspaceRoot + "/tools/x") # all` + missing},
		"on one line": {
			"      (workspaceRoot + \"/go.mod\") (goFiles \"detach\") (goFiles \"passkey\") (workspaceRoot + \"/tools/x\")\n",
			`(goFiles "detach")`, `(goFiles "detach") (goFiles "outbound")`},
		"first on one line": {
			"      (workspaceRoot + \"/go.mod\") (goFiles \"passkey\") (workspaceRoot + \"/tools/x\")\n",
			`(goFiles "passkey")`, `(goFiles "outbound") (goFiles "passkey")`},
	} {
		t.Run(name, func(t *testing.T) {
			src := build(tc.entries)
			files := goTree(map[string]string{"go-packages/z/z.go": "package z\n"})
			got := findings(t, src, newMemory(files), Project{Root: top})
			if len(got) != 1 {
				t.Fatalf("got %+v, want one finding", got)
			}
			if want := strings.Replace(src, tc.old, tc.new, 1); got[0].Fixed != want {
				t.Errorf("the fix gives\n%s\nwant\n%s", got[0].Fixed, want)
			}
			expect(t, "after the fix", got[0].Fixed, files)
		})
	}
}

func TestFixStyles(t *testing.T) {
	for name, tc := range map[string]struct{ src, want, at string }{
		"path literals": {
			`{ lib, buildGoModule }: buildGoModule { src = lib.fileset.toSource { root = ../..; fileset = lib.fileset.unions [ ../../go.mod ./. ]; }; subPackages = [ "tools/x" ]; }`,
			`./. ../../go-packages/outbound ]`, `lib.fileset.unions [`},
		"root plus a string": {
			`{ lib, buildGoModule }: buildGoModule { src = lib.fileset.toSource { root = ../..; fileset = lib.fileset.unions [ (../.. + "/go.mod") (../.. + "/tools/x") ]; }; subPackages = [ "tools/x" ]; }`,
			`(../.. + "/tools/x") (../.. + "/go-packages/outbound") ]`, `lib.fileset.unions [`},
		"list with a name": {
			`{ lib, buildGoModule, r }: let files = [ (r + "/go.mod") (r + "/tools/x") ]; in buildGoModule { src = lib.fileset.toSource { root = r; fileset = lib.fileset.unions files; }; subPackages = [ "tools/x" ]; }`,
			`(r + "/tools/x") (r + "/go-packages/outbound") ]`, `[`},
		"no list": {
			`{ lib, buildGoModule }: buildGoModule { src = lib.fileset.toSource { root = ../..; fileset = lib.fileset.union ../../go.mod ./.; }; subPackages = [ "tools/x" ]; }`,
			``, `fileset`},
		"function with another prefix": {
			build("      (workspaceRoot + \"/go.mod\")\n      (goFiles \"detach\")\n      (workspaceRoot + \"/tools/x\")\n") + "\n",
			`(goFiles "outbound")`, `lib.fileset.unions [`},
	} {
		got := findings(t, tc.src, newMemory(goTree(nil)), Project{Root: top})
		if len(got) != 1 || got[0].At != tc.at {
			t.Errorf("%s: got %+v, want one finding at %q", name, got, tc.at)
			continue
		}
		if !strings.Contains(got[0].Fixed, tc.want) || (tc.want == "") != (got[0].Fixed == "") {
			t.Errorf("%s: the fix gives\n%s\nwant %s", name, got[0].Fixed, tc.want)
		}
	}
	// The function reaches only go-packages.
	src := build(usual + "      (goFiles \"outbound\")\n")
	files := goTree(map[string]string{"go-packages/outbound/o.go": "package outbound\n\nimport _ \"example.com/m/lib/z\"\n", "lib/z/z.go": "package z\n"})
	got := findings(t, src, newMemory(files), Project{Root: top})
	if len(got) != 1 || !strings.Contains(got[0].Fixed, "(goFiles \"outbound\")\n      (workspaceRoot + \"/lib/z\")\n") {
		t.Errorf("outside the prefix: got %+v", got)
	}
}

func TestApplies(t *testing.T) {
	for src, want := range map[string]bool{
		build(usual):              true,
		`{ src = toSource { }; }`: false,
		`{ subPackages = [ ]; }`:  false,
		`{ }`:                     false,
	} {
		if got := Applies([]byte(src)); got != want {
			t.Errorf("Applies = %v, want %v for %s", got, want, src)
		}
	}
}

func TestCacheAndLimits(t *testing.T) {
	src := build(usual)
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	disk := newMemory(goTree(nil))
	cache := &Cache{Disk: disk}
	run := func(ctx context.Context) (int, error) {
		got, err := Check(ctx, tree, scopes.Analyze(tree), filepath.Join(top, "tools", "x", "package.nix"), Project{Root: top}, cache)
		return len(got), err
	}
	want := func(n int) {
		t.Helper()
		if got, err := run(context.Background()); err != nil || got != n {
			t.Fatalf("got %d findings and %v, want %d", got, err, n)
		}
	}
	want(1)
	first := disk.reads
	want(1)
	if again := disk.reads - first; again > 1 { // go.mod
		t.Errorf("the second check read %d files", again)
	}
	// Another time or another size is another file.
	const client = "tools/x/internal/client/c.go"
	text := disk.files[client].Data
	disk.files[client] = &fstest.MapFile{Data: bytes.Replace(text, []byte("outbound"), []byte("nothing!"), 1), ModTime: time.Unix(2000, 0)}
	want(0)
	disk.files[client] = &fstest.MapFile{Data: append(text, "// more\n"...), ModTime: time.Unix(2000, 0)}
	want(1)
	// A file written just now can change again without another time.
	now := time.Now()
	disk.files[client] = &fstest.MapFile{Data: text, ModTime: now}
	want(1)
	disk.files[client] = &fstest.MapFile{Data: bytes.Replace(text, []byte("outbound"), []byte("nothing!"), 1), ModTime: now}
	want(0)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("after the end of its context: %v", err)
	}

	files := goTree(nil)
	for i := range maxPackages + 1 {
		files[fmt.Sprintf("tools/x/p%d/p.go", i)] = fmt.Sprintf("package p\n\nimport _ \"example.com/m/tools/x/p%d\"\n", i+1)
	}
	files["tools/x/main.go"] = "package main\n\nimport (\n\t_ \"example.com/m/go-packages/outbound\"\n\t_ \"example.com/m/tools/x/p0\"\n)\n"
	expect(t, "too many packages", src, files)
}

// TestDoublingList has a list that doubles with every name, and one that never ends.
func TestDoublingList(t *testing.T) {
	var b strings.Builder
	b.WriteString("{ lib, r }: let l0 = [ (r + \"/go.mod\") ];\n")
	for i := range 60 {
		fmt.Fprintf(&b, "l%d = l%d ++ l%d;\n", i+1, i, i)
	}
	b.WriteString("a = b; b = a; in ")
	for _, list := range []string{"l60", "a"} {
		expect(t, list, b.String()+"{ src = lib.fileset.toSource { root = r; fileset = lib.fileset.unions "+list+"; }; subPackages = [ \"tools/x\" ]; }", goTree(nil))
	}
}
