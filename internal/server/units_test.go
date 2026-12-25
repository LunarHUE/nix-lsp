package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/mistakes"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

var unitFiles = map[string]string{
	"nas.nix": `{ lib, ... }: {
  systemd.services.nas-storage = {
    description = "Mounts [the] disks";
    wantedBy = [ "multi-user.target" ];
  };
  systemd.services."nas-backup@" = { };
  systemd.user.services.nas-tray = { };
  systemd.timers.nas-storage = { };
}
`,
	"more.nix": `{ lib, ... }: {
  systemd = { services = { nas-storage.after = [ "network.target" ]; nas-check = { requires = [ "nas-storage.service" ]; }; }; };
  systemd.user.services.nas-storage = { };
}
`,
	"list.nix": `[ "nas-storage.service" "nas-storage.socket" ]
`,
}

// at opens asks.nix with src and returns its address and the position of the mark.
func (o *ownTester) at(src string) (uri string, pos syntax.Position) {
	o.Helper()
	i := strings.Index(src, cursorMark)
	src = strings.Replace(src, cursorMark, "", 1)
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		o.Fatal(err)
	}
	openDocument(o.T, o.handler, o.uri("asks.nix"), src)
	return o.uri("asks.nix"), tree.PositionAt(i)
}

func (o *ownTester) close(name string) {
	o.Helper()
	params := mustJSON(o.T, map[string]any{"textDocument": map[string]any{"uri": o.uri(name)}})
	if _, err := o.handler.Handle(context.Background(), lsp.MethodTextDocumentDidClose, params); err != nil {
		o.Fatal(err)
	}
}

// places renders locations as file:line:text.
func (o *ownTester) places(locations []Location) string {
	o.Helper()
	var out []string
	for _, l := range locations {
		path, err := uriPath(l.URI)
		if err != nil {
			o.Fatal(err)
		}
		content := ""
		if doc := o.handler.session.Snapshot().Open[path]; doc != nil {
			content = string(doc.File.Content())
		} else if data, err := os.ReadFile(path); err == nil {
			content = string(data)
		}
		line := strings.Split(content, "\n")[l.Range.Start.Line]
		out = append(out, fmt.Sprintf("%s:%d:%s", filepath.Base(path), l.Range.Start.Line+1, line[l.Range.Start.Character:l.Range.End.Character]))
	}
	return strings.Join(out, " ")
}

func (o *ownTester) definitions(uri string, pos syntax.Position) []Location {
	o.Helper()
	result, err := o.handler.Handle(context.Background(), lsp.MethodTextDocumentDefinition, positionParams(o.T, uri, pos.Line, pos.Character))
	if err != nil {
		o.Fatal(err)
	}
	switch result := result.(type) {
	case *Location:
		if result != nil {
			return []Location{*result}
		}
	case []Location:
		return result
	}
	return nil
}

func TestUnitDefinition(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	for _, tc := range []struct{ src, want string }{
		{`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`, "nas.nix:2:nas-storage more.nix:2:nas-storage"},
		{`{ systemd.services.a.after = [ "▮nas-storage.timer" ]; }`, "nas.nix:8:nas-storage"},
		{`{ systemd.user.services.a.after = [ "nas-storage.service▮" ]; }`, "more.nix:3:nas-storage"},
		{`{ systemd.user.services.a.after = [ "nas-▮check.service" ]; }`, "more.nix:2:nas-check"},
		{`{ systemd.services.a.wants = [ "nas-back▮up@home.service" ]; }`, `nas.nix:6:"nas-backup@"`},
		{`let u = "nas-▮storage.service"; in { systemd.services.a.wants = [ u ]; }`, "nas.nix:2:nas-storage more.nix:2:nas-storage"},
		{`{ systemd.timers.a.timerConfig.Unit = "nas-▮check.service"; }`, "more.nix:2:nas-check"},
		{`{ systemd.services = { own = { }; a.after = [ "o▮wn.service" ]; }; }`, "asks.nix:1:own"},
		{`{ x = "nas-▮check.service"; }`, "more.nix:2:nas-check"},
		{`{ systemd.services.a.after = [ "nas-▮storage.socket" ]; }`, ""},
		{`{ systemd.services.a.after = [ "network▮.target" ]; }`, ""},
		{`{ x = "nas-▮storage"; }`, ""},
	} {
		if got := o.places(o.definitions(o.at(tc.src))); got != tc.want {
			t.Errorf("%s\ngot  %s\nwant %s", tc.src, got, tc.want)
		}
	}
}

func TestUnitHover(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	o.definitions(o.at(`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`)) // waits for the index
	got := o.hoverAt(`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`)
	for _, want := range []string{"**nas-storage.service**", `Mounts \[the] disks`, "[nas.nix:2](file://", "[more.nix:2](file://"} {
		if !strings.Contains(got, want) {
			t.Errorf("got %q without %q", got, want)
		}
	}
	for _, src := range []string{`{ systemd.services.a.after = [ "ssh▮d.service" ]; }`, `{ x = "sshd▮.service"; }`} {
		if got := o.hoverAt(src); got != "" {
			t.Errorf("%s: got %q", src, got)
		}
	}
}

// The first question starts the work, and opening a file with units does too.
func TestUnitsAreReadOnOpen(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	if o.handler.own.unitsAsked {
		t.Fatal("the units were read before anything asked")
	}
	o.at(`{ systemd.services.a.after = [ "▮sshd.service" ]; }`)
	o.wait()
	if own := o.handler.session.Snapshot().Own; own == nil || own.units == nil {
		t.Error("the units were not read")
	}
}

func TestUnitReferences(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	const all = "list.nix:1:nas-storage.service more.nix:2:nas-storage more.nix:2:nas-storage.service nas.nix:2:nas-storage"
	for _, tc := range []struct{ src, want string }{
		{`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`, "asks.nix:1:nas-storage.service " + all},
		{`{ systemd.services.nas-▮storage = { }; }`, "asks.nix:1:nas-storage " + all},
		{`{ systemd.services = { nas-▮storage.enable = true; }; }`, "asks.nix:1:nas-storage " + all},
		{`{ systemd.services."nas-▮backup@" = { }; x = "nas-backup@a.service"; }`, `asks.nix:1:"nas-backup@" asks.nix:1:nas-backup@a.service nas.nix:6:"nas-backup@"`},
		{`{ systemd.services.a.wants = [ "multi-▮user.target" ]; }`, "asks.nix:1:multi-user.target nas.nix:4:multi-user.target"},
		{`{ systemd.user.services.a.wants = [ "nas-▮storage.service" ]; }`, "asks.nix:1:nas-storage.service list.nix:1:nas-storage.service more.nix:3:nas-storage"},
	} {
		uri, pos := o.at(tc.src)
		got := strings.Fields(o.places(requestReferences(t, o.handler, uri, pos.Line, pos.Character, true)))
		slices.Sort(got)
		if got := strings.Join(got, " "); got != tc.want {
			t.Errorf("%s\ngot  %s\nwant %s", tc.src, got, tc.want)
		}
	}
	uri, pos := o.at(`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`)
	if got := o.places(requestReferences(t, o.handler, uri, pos.Line, pos.Character, false)); strings.Contains(got+" ", "nas-storage ") {
		t.Errorf("got definitions without asking: %s", got)
	}
}

func TestUnitCompletion(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	o.definitions(o.at(`{ systemd.services.a.after = [ "nas-▮storage.service" ]; }`))
	for _, tc := range []struct {
		src   string
		first string
		want  string // some labels
		not   string
	}{
		{`{ systemd.services.its-own.after = [ "▮" ]; }`, "", "nas-storage.service nas-storage.timer nas-check.service network-online.target", "nas-tray.service its-own.service"},
		{`{ systemd.services.a.wantedBy = [ "▮" ]; }`, "multi-user.target", "nas-storage.service timers.target", ""},
		{`{ systemd.services.a.after = [ "nas-ch▮" ]; }`, "nas-check.service", "nas-check.service", "nas-storage.service"},
		{`{ systemd.user.services.a.after = [ "nas▮" ]; }`, "", "nas-tray.service nas-storage.service", "nas-check.service"},
		{`{ systemd.sockets.a.socketConfig.Service = "▮"; }`, "", "nas-check.service", "nas-storage.timer multi-user.target"},
		{"{ systemd.services.a = { after = [ \"nas-ch▮\n  wants = [ ]; }; }", "", "nas-check.service", "nas-storage.service"},
		{`{ systemd.services.a = { after = [ "nas-ch▮`, "", "nas-check.service", "nas-storage.service"},
	} {
		list, applied := o.complete(t, tc.src)
		got := listLabels(list)
		slices.SortStableFunc(got, func(a, b string) int { return strings.Compare(sortText(list, a), sortText(list, b)) })
		if tc.first != "" && (len(got) == 0 || got[0] != tc.first) {
			t.Errorf("%s: the first of %v is not %s", tc.src, got, tc.first)
		}
		for _, want := range strings.Fields(tc.want) {
			if !slices.Contains(got, want) {
				t.Errorf("%s: %v lacks %s", tc.src, got, want)
			}
		}
		for _, not := range strings.Fields(tc.not) {
			if slices.Contains(got, not) {
				t.Errorf("%s: %v has %s", tc.src, got, not)
			}
		}
		if text := applied["nas-check.service"]; text != "" && !strings.Contains(text, `"nas-check.service`) {
			t.Errorf("%s: the item gives %s", tc.src, text)
		}
	}
	for _, src := range []string{`{ x = "▮"; }`, `{ systemd.services.a.description = "▮"; }`, `{ systemd.services.a.after = [ ▮ ]; }`} {
		list, _ := o.complete(t, src)
		if slices.Contains(listLabels(list), "nas-check.service") {
			t.Errorf("%s offers units", src)
		}
	}
}

func sortText(list *CompletionList, label string) string {
	for _, item := range list.Items {
		if item.Label == label {
			return item.SortText + item.Label
		}
	}
	return ""
}

const misspelled = `{ systemd.services.web-front.after = [ "nas-storge.service" ]; }`

func TestUnknownUnit(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	uri := o.uri("asks.nix")
	openDocument(t, o.handler, uri, misspelled)
	d := waitForDiagnosticCode(t, o.handler, uri, mistakes.CodeUnknownUnit)
	if want := "no file in the workspace defines the unit nas-storge.service; did you mean nas-storage.service?"; d.Message != want {
		t.Errorf("got %q", d.Message)
	}
	at := strings.Index(misspelled, "nas-storge")
	actions := requestCodeActions(t, o.handler, uri, 0, at, 0, at, nil)
	i := slices.IndexFunc(actions, func(a CodeAction) bool { return a.Title == "Change to 'nas-storage.service'" })
	if i < 0 {
		t.Fatalf("no quick fix in %+v", actions)
	}
	if edits := actions[i].Edit.Changes[uri]; len(edits) != 1 || edits[0].NewText != "nas-storage.service" || edits[0].Range.Start.Character != at {
		t.Errorf("got %+v", edits)
	}
	for _, src := range []string{
		"{\n  # nixls: ignore unknown-unit\n  systemd.services.web-front.after = [ \"nas-storge.service\" ];\n}",
		strings.Replace(misspelled, "storge", "storage", 1),
	} {
		openDocument(t, o.handler, uri, src)
		waitForDiagnostics(t, o.handler, uri, 0)
	}
}

// The warning follows the other files, which can be open with changes.
func TestUnknownUnitFollowsOtherFiles(t *testing.T) {
	o := newOwnTester(t, map[string]string{"nas.nix": unitFiles["nas.nix"], "web.nix": misspelled})
	o.handler.own.eager = true
	uri := o.uri("web.nix")
	waitForDiagnosticCode(t, o.handler, uri, mistakes.CodeUnknownUnit)

	openDocument(t, o.handler, o.uri("nas.nix"), `{ systemd.services.nas-storge = { }; }`)
	o.wait() // for the index
	waitForDiagnostics(t, o.handler, uri, 0)
	o.close("nas.nix")
	waitForDiagnosticCode(t, o.handler, uri, mistakes.CodeUnknownUnit)

	writeFile(t, filepath.Join(o.root, "nas.nix"), `{ systemd.services.other = { }; }`)
	o.changed("nas.nix", 2)
	waitForDiagnostics(t, o.handler, uri, 0)
}

// Answers follow the text in the editor, also in files that moved since the index.
func TestUnitPlacesFollowEdits(t *testing.T) {
	o := newOwnTester(t, unitFiles)
	ask := `{ systemd.services.a.after = [ "nas-▮check.service" ]; }`
	o.definitions(o.at(ask))
	openDocument(t, o.handler, o.uri("more.nix"), "\n\n"+unitFiles["more.nix"])
	if got := o.places(o.definitions(o.at(ask))); got != "more.nix:4:nas-check" {
		t.Errorf("got %s", got)
	}
	o.wait()
	writeFile(t, filepath.Join(o.root, "more.nix"), "\n"+unitFiles["more.nix"])
	o.close("more.nix")
	o.changed("more.nix", 2)
	if got := o.places(o.definitions(o.at(ask))); got != "more.nix:3:nas-check" {
		t.Errorf("got %s", got)
	}
}
