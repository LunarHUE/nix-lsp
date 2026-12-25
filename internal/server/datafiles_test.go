package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/datakeys"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	pinJSON = `{
  "hash": "sha256-abc",
  "version": "1.2",
  "é😀": {"deep": [1, 2]}
}
`
	pinTOML = "[package]\nversion = \"0.3\"\nyear = 1979-05-27\n"
)

var pinFiles = map[string]string{"nix/pin.json": pinJSON, "nix/Cargo.toml": pinTOML}

// withFiles returns files with more.
func withFiles(more ...string) map[string]string {
	files := map[string]string{}
	for name, text := range pinFiles {
		files[name] = text
	}
	for i := 0; i < len(more); i += 2 {
		files[more[i]] = more[i+1]
	}
	return files
}

// place spells what go to definition finds.
func (p *passedTester) place(name, marked string) string {
	p.Helper()
	pos := p.find(name, marked)
	at := requestDefinition(p.T, p.handler, p.uri(name), pos.Line, pos.Character)
	if at == nil {
		return ""
	}
	rel := strings.TrimPrefix(at.URI, p.uri("")+"/")
	return fmt.Sprintf("%s %d:%d-%d", rel, at.Range.Start.Line+1, at.Range.Start.Character, at.Range.End.Character)
}

func (p *passedTester) open(name string) {
	p.Helper()
	text, err := os.ReadFile(filepath.Join(p.root, filepath.FromSlash(name)))
	if err != nil {
		p.Fatal(err)
	}
	openDocument(p.T, p.handler, p.uri(name), string(text))
	p.wait()
}

func TestDataHoverAndDefinition(t *testing.T) {
	const head = "{ lib, ... }:\nlet pin = lib.importJSON ./pin.json; cargo = builtins.fromTOML (builtins.readFile ./Cargo.toml); in\n"
	for _, tc := range []struct{ name, src, hover, place string }{
		{"a string", head + "pin.ha▮sh", "\"sha256-abc\"", "nix/pin.json 2:3-7"},
		{"direct", "{ lib }: (lib.importJSON ./pin.json).ver▮sion", "\"1.2\"", "nix/pin.json 3:3-10"},
		{"inherit", head + "{ inherit (pin) ha▮sh; }", "\"sha256-abc\"", "nix/pin.json 2:3-7"},
		{"a set", head + `pin."é▮😀"`, "{\n  deep = [ 2 items ];\n}", "nix/pin.json 4:3-6"},
		{"deeper", head + `pin."é😀".de▮ep`, "[ 2 items ]", "nix/pin.json 4:11-15"},
		{"TOML", head + "cargo.package.vers▮ion", "\"0.3\"", "nix/Cargo.toml 2:0-7"},
		{"a table", head + "cargo.pack▮age.version", "{\n  version = \"0.3\";\n  year = …;\n}", "nix/Cargo.toml 1:1-8"},
		{"a date", head + "cargo.package.ye▮ar", "Nix may not read this value", "nix/Cargo.toml 3:0-4"},
		{"with a fallback", head + "pin.ha▮sh or null", "\"sha256-abc\"", "nix/pin.json 2:3-7"},
		{"missing", head + "pin.dig▮est", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPassedTester(t, withFiles("nix/a.nix", strings.Replace(tc.src, cursorMark, "", 1)))
			got := p.hover("nix/a.nix", tc.src)
			if tc.hover == "" && got != "" || !strings.Contains(got, tc.hover) {
				t.Errorf("hover is %q, want %q", got, tc.hover)
			}
			if tc.hover != "" && !strings.Contains(got, "[nix/") {
				t.Errorf("hover %q does not name the file", got)
			}
			if got := p.place("nix/a.nix", tc.src); got != tc.place {
				t.Errorf("definition is %q, want %q", got, tc.place)
			}
		})
	}
}

// The use of a local name shows the value, and still leads to where the file binds it.
func TestDataLocalName(t *testing.T) {
	const src = "{ lib }: let inherit (lib.importJSON ./pin.json) version; v = version; in [ version v ]"
	p := newPassedTester(t, withFiles("nix/a.nix", src))
	for _, marked := range []string{"[ ver▮sion v ]", "version ▮v ]"} {
		if got := p.hover("nix/a.nix", marked); !strings.Contains(got, `"1.2"`) {
			t.Errorf("%s: hover is %q", marked, got)
		}
		if got := p.place("nix/a.nix", marked); !strings.HasPrefix(got, "nix/a.nix ") {
			t.Errorf("%s: definition is %q", marked, got)
		}
	}
}

// A caller can pass the folder of the file, or what is in it.
func TestDataPassed(t *testing.T) {
	p := newPassedTester(t, withFiles(
		"flake.nix", "{ outputs = _: { }; }",
		"nix/default.nix", "{ lib }: import ./sub/a.nix { inherit lib; root = ./.; pin = lib.importJSON ./pin.json; }",
		"nix/sub/a.nix", `{ lib, root, pin }: [ (lib.importJSON (root + "/pin.json")).hash pin.version pin.absent ]`))
	for marked, want := range map[string]string{"pin.json\")).ha▮sh": "2:3-7", "pin.ver▮sion": "3:3-10"} {
		if got := p.place("nix/sub/a.nix", marked); got != "nix/pin.json "+want {
			t.Errorf("%s: definition is %q", marked, got)
		}
		if got := p.hover("nix/sub/a.nix", marked); !strings.Contains(got, "nix/pin.json") {
			t.Errorf("%s: hover is %q", marked, got)
		}
	}
	p.open("nix/sub/a.nix")
	if diagnostics, _ := shown(p.handler, p.uri("nix/sub/a.nix")); slices.Contains(codesOf(diagnostics), datakeys.CodeMissingDataKey) {
		t.Errorf("another caller could pass something else: %+v", diagnostics)
	}
}

func TestDataCompletion(t *testing.T) {
	const head = "{ lib }: let pin = lib.importJSON ./pin.json; in "
	for _, tc := range []struct{ name, src, want string }{
		{"all", head + "pin.▮", `hash="sha256-abc" version="1.2" é😀={ deep }`},
		{"some", head + "pin.ve▮", `version="1.2"`},
		{"deeper", head + "{ a = pin.\"é😀\".▮; }", `deep=[ 2 items ]`},
		{"inherit", head + "{ inherit (pin) hash ▮; }", `version="1.2" é😀={ deep }`},
		{"of no set", head + "pin.hash.▮", ""},
		{"of a missing key", head + "pin.absent.▮", ""},
	} {
		p := newPassedTester(t, withFiles("nix/a.nix", "1"))
		p.open("nix/a.nix")
		at := strings.Index(tc.src, cursorMark)
		src := strings.Replace(tc.src, cursorMark, "", 1)
		p.edit("nix/a.nix", src)
		tree, err := syntax.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		pos := tree.PositionAt(at)
		var got []string
		if list := requestCompletionList(t, p.handler, p.uri("nix/a.nix"), pos.Line, pos.Character); list != nil {
			for _, item := range list.Items {
				got = append(got, item.Label+"="+item.Detail)
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDataSecrets(t *testing.T) {
	files := map[string]string{
		"secrets/db.json": `{"password": "hunter2"}`, "x.json": `{"password": "hunter2", "sops": {}}`,
		"a.nix": "{ lib }: [ (lib.importJSON ./secrets/db.json).password (lib.importJSON ./x.json).password (lib.importJSON ./link.json).password ]",
	}
	p := newPassedTester(t, files)
	if err := os.Symlink("secrets/db.json", filepath.Join(p.root, "link.json")); err != nil {
		t.Skip(err)
	}
	for _, marked := range []string{"db.json).pass▮word", "x.json).pass▮word", "link.json).pass▮word"} {
		if got := p.hover("a.nix", marked); !strings.Contains(got, "hidden") || strings.Contains(got, "hunter2") {
			t.Errorf("%s: hover is %q", marked, got)
		}
		if got := p.place("a.nix", marked); !strings.Contains(got, ".json 1:2-10") {
			t.Errorf("%s: definition is %q", marked, got)
		}
		pos := p.find("a.nix", marked)
		for _, item := range requestCompletionList(t, p.handler, p.uri("a.nix"), pos.Line, pos.Character).Items {
			if item.Label != "password" || item.Detail != "" {
				t.Errorf("%s: completion offers %+v", marked, item)
			}
		}
	}
}

// A link out of the workspace is not followed.
func TestDataOutside(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "x.json")
	writeFile(t, outside, `{"hash": "outside"}`)
	p := newPassedTester(t, map[string]string{"a.nix": "{ lib }: [ (lib.importJSON ./link.json).hash (lib.importJSON " + outside + ").hash ]"})
	if err := os.Symlink(outside, filepath.Join(p.root, "link.json")); err != nil {
		t.Skip(err)
	}
	for _, marked := range []string{"link.json).ha▮sh", "x.json).ha▮sh"} {
		if got := p.hover("a.nix", marked) + p.place("a.nix", marked); got != "" {
			t.Errorf("%s: got %q", marked, got)
		}
	}
}

func missingKeys(t *testing.T, h *Handler, uri string) (found []protocolDiagnostic) {
	t.Helper()
	for _, d := range settled(t, h, uri) {
		if d.Code == datakeys.CodeMissingDataKey {
			found = append(found, d)
		}
	}
	return found
}

func TestMissingDataKey(t *testing.T) {
	const src = "{ lib }: let pin = lib.importJSON ./pin.json; in [ pin.hsah pin.version ]"
	p := newPassedTester(t, withFiles("nix/a.nix", src))
	p.open("nix/a.nix")
	uri := p.uri("nix/a.nix")
	found := missingKeys(t, p.handler, uri)
	if len(found) != 1 || !strings.Contains(found[0].Message, "`hsah` is not in pin.json") {
		t.Fatalf("got %+v", found)
	}
	if got := titles(actionsFor(t, p.handler, uri, found[0])); !slices.Contains(got, "Change to 'hash' (quickfix)") || !slices.Contains(got, "Ignore missing-data-key here (quickfix)") {
		t.Errorf("actions are %q", got)
	}
	action := actionByTitle(t, actionsFor(t, p.handler, uri, found[0]), "Change to 'hash'")
	if got := applyEdits(t, src, editsFor(t, action, uri)); got != strings.Replace(src, "hsah", "hash", 1) {
		t.Errorf("the fix gives %s", got)
	}

	p.edit("nix/a.nix", "# nixls: ignore missing-data-key\n"+src)
	if found := missingKeys(t, p.handler, uri); len(found) > 0 {
		t.Errorf("the comment does not silence %+v", found)
	}
}

// The data file is read again when it changes, though no editor reports it.
func TestMissingDataKeyFollowsTheFile(t *testing.T) {
	const src = "{ lib }: (lib.importJSON ./pin.json).digest"
	for _, open := range []bool{true, false} {
		p := newPassedTester(t, withFiles("nix/a.nix", src))
		if open {
			p.open("nix/a.nix")
		}
		uri, pin := p.uri("nix/a.nix"), filepath.Join(p.root, "nix/pin.json")
		look := func(step string, want int) {
			t.Helper()
			p.handler.keeper.CheckFiles()
			p.wait()
			if found := missingKeys(t, p.handler, uri); len(found) != want {
				t.Errorf("open %v, %s: got %+v, want %d", open, step, found, want)
			}
		}
		look("at first", 1)
		writeFile(t, pin, `{"digest": 1}`)
		look("with the key", 0)
		if got := p.hover("nix/a.nix", ").dig▮est"); !strings.Contains(got, "1") {
			t.Errorf("hover is %q", got)
		}
		writeFile(t, pin, `{"digest": 1,}`)
		look("broken", 0)
		writeFile(t, pin, `{"digesr": 1}`)
		look("without it", 1)
		if err := os.Remove(pin); err != nil {
			t.Fatal(err)
		}
		look("gone", 0)
		writeFile(t, pin, `{}`)
		look("back", 1)
	}
}

// Nix does not see a file of a flake before git tracks it.
func TestMissingDataKeyTracked(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{ outputs = _: { }; }")
	writeFile(t, filepath.Join(root, "a.nix"), "{ lib }: (lib.importJSON ./pin.json).digest")
	runGit(t, root, "init", "-q")
	runGit(t, root, "add", ".")
	writeFile(t, filepath.Join(root, "pin.json"), "{}")
	h := newTestHandler()
	t.Cleanup(h.Close)
	initWorkspace(t, h, root)
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	if found := missingKeys(t, h, uri); len(found) > 0 {
		t.Errorf("untracked: got %+v", found)
	}
	runGit(t, root, "add", "pin.json")
	h.keeper.Poll()
	if found := missingKeys(t, h, uri); len(found) != 1 {
		t.Errorf("tracked: got %+v", found)
	}
}

func TestDataCache(t *testing.T) {
	c := newDataCache()
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)
	write := func(name, text string) dataKey {
		path := filepath.Join(dir, name)
		writeFile(t, path, text)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		return dataKey{path: path}
	}
	a := write("a.json", `{"a": 1}`)
	first := c.read(a)
	if first == nil || c.read(a) != first {
		t.Error("a file that did not change is read again")
	}
	if write("a.json", `{"ab": 1}`); c.read(a) == first {
		t.Error("a file that changed is not read again")
	}
	if c.read(write("long.json", `"`+strings.Repeat("x", maxDataFile)+`"`)) != nil {
		t.Error("a file over the limit is read")
	}
	if c.read(write("full.json", `"`+strings.Repeat("x", maxDataFile-2)+`"`)) == nil {
		t.Error("a file at the limit is not read")
	}
	for i := range 6 { // each takes many times its length
		c.read(write(fmt.Sprint(i, ".json"), "["+strings.Repeat("[],", maxDataFile/12)+"[]]"))
	}
	size := 0
	for at := c.order.Front(); at != nil; at = at.Next() {
		size += at.Value.(dataEntry).size
	}
	if size != c.size || size > maxDataCache || size < maxDataCache/2 || len(c.entries) != c.order.Len() || c.order.Len() > 5 {
		t.Errorf("%d files with %d bytes are kept, counted as %d", len(c.entries), size, c.size)
	}
	if project.FileStamp(a.path) == "" {
		t.Error("the test needs an old file")
	}
}
