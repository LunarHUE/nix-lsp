package server

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// flakeActionWorkspace writes src as the root flake.nix, discovers the
// workspace, opens the file, and waits for wantDiagnostics diagnostics to land.
// It returns the flake.nix URI.
func flakeActionWorkspace(t *testing.T, handler *Handler, src string, wantDiagnostics int) string {
	t.Helper()
	root := t.TempDir()
	flakePath := filepath.Join(root, "flake.nix")
	writeFile(t, flakePath, src)
	initWorkspace(t, handler, root)
	uri := mustURI(t, flakePath)
	openDocument(t, handler, uri, src)
	waitForDiagnostics(t, handler, uri, wantDiagnostics)
	return uri
}

// actionByTitle returns the action with the given title, or fails.
func actionByTitle(t *testing.T, actions []CodeAction, title string) CodeAction {
	t.Helper()
	for _, a := range actions {
		if a.Title == title {
			return a
		}
	}
	t.Fatalf("action %q not found in %+v", title, actionTitles(actions))
	return CodeAction{}
}

func actionTitles(actions []CodeAction) []string {
	titles := make([]string, 0, len(actions))
	for _, a := range actions {
		titles = append(titles, a.Title)
	}
	return titles
}

// applyEdits applies edits (for a single document) to src and returns the
// result. It sorts descending by start so sequential application over the
// original offsets stays valid, matching how a conforming LSP client applies a
// non-overlapping edit set.
func applyEdits(t *testing.T, src string, edits []TextEdit) string {
	t.Helper()
	sorted := append([]TextEdit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return protocolRangeLess(sorted[j].Range, sorted[i].Range)
	})
	out := src
	for _, e := range sorted {
		start := offsetOf(t, out, e.Range.Start)
		end := offsetOf(t, out, e.Range.End)
		out = out[:start] + e.NewText + out[end:]
	}
	return out
}

// offsetOf converts a protocol position into a byte offset in src.
func offsetOf(t *testing.T, src string, pos protocolPosition) int {
	t.Helper()
	index := textpos.NewIndex([]byte(src))
	offset := index.OffsetAt(textpos.Position{Line: pos.Line, Character: pos.Character})
	if toProtocolPosition(index.PositionAt(offset)) != pos {
		t.Fatalf("position %+v out of range in %q", pos, src)
	}
	return offset
}

// editsFor returns the single document's edits from an action's WorkspaceEdit.
func editsFor(t *testing.T, action CodeAction, uri string) []TextEdit {
	t.Helper()
	if action.Edit == nil {
		t.Fatalf("action %q has no edit", action.Title)
	}
	edits, ok := action.Edit.Changes[uri]
	if !ok {
		t.Fatalf("action %q edit has no changes for %s (%+v)", action.Title, uri, action.Edit.Changes)
	}
	return edits
}

const unusedSugarFlake = "{\n" +
	"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
	"  inputs.dead.url = \"github:x/dead\";\n" +
	"  outputs = { self, nixpkgs }: {};\n" +
	"}\n"

func TestFlakeActionRemoveUnusedInputSugar(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	uri := flakeActionWorkspace(t, handler, unusedSugarFlake, 1)

	line, char := posOf(t, unusedSugarFlake, "dead", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+4, nil)

	remove := actionByTitle(t, actions, "Remove input 'dead'")
	if remove.Kind != "quickfix" {
		t.Errorf("kind = %q, want quickfix", remove.Kind)
	}
	if remove.IsPreferred {
		t.Error("Remove IsPreferred = true, want false")
	}
	if len(remove.Diagnostics) != 1 || remove.Diagnostics[0].Code != "unused-input" {
		t.Errorf("diagnostics = %+v, want one unused-input", remove.Diagnostics)
	}

	// Applying the deletion removes the whole `dead` line including its newline.
	want := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  outputs = { self, nixpkgs }: {};\n" +
		"}\n"
	if got := applyEdits(t, unusedSugarFlake, editsFor(t, remove, uri)); got != want {
		t.Errorf("after Remove:\n got %q\nwant %q", got, want)
	}
}

func TestFlakeActionAddUnusedInputToOutputs(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	uri := flakeActionWorkspace(t, handler, unusedSugarFlake, 1)

	line, char := posOf(t, unusedSugarFlake, "dead", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+4, nil)

	add := actionByTitle(t, actions, "Add 'dead' to outputs")
	if add.IsPreferred {
		t.Error("Add IsPreferred = true, want false")
	}
	edits := editsFor(t, add, uri)
	if len(edits) != 1 {
		t.Fatalf("add edits = %d, want 1", len(edits))
	}
	if edits[0].NewText != ", dead" {
		t.Errorf("add newText = %q, want %q", edits[0].NewText, ", dead")
	}
	// The insert is zero-width at the anchor.
	if edits[0].Range.Start != edits[0].Range.End {
		t.Errorf("add range = %+v, want zero-width", edits[0].Range)
	}

	want := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.dead.url = \"github:x/dead\";\n" +
		"  outputs = { self, nixpkgs, dead }: {};\n" +
		"}\n"
	if got := applyEdits(t, unusedSugarFlake, edits); got != want {
		t.Errorf("after Add:\n got %q\nwant %q", got, want)
	}
}

func TestFlakeActionRemoveUnusedInputNested(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	src := "{\n" +
		"  inputs = {\n" +
		"    nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"    dead.url = \"github:x/dead\";\n" +
		"  };\n" +
		"  outputs = { self, nixpkgs }: {};\n" +
		"}\n"
	uri := flakeActionWorkspace(t, handler, src, 1)

	// occurrence 0 of "dead" is the input name (occurrence 1 is inside the url).
	line, char := posOf(t, src, "dead", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+4, nil)

	remove := actionByTitle(t, actions, "Remove input 'dead'")
	// The inner `dead.url = ...;` binding sits alone on its line, so the deletion
	// takes the whole line including its newline.
	want := "{\n" +
		"  inputs = {\n" +
		"    nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  };\n" +
		"  outputs = { self, nixpkgs }: {};\n" +
		"}\n"
	if got := applyEdits(t, src, editsFor(t, remove, uri)); got != want {
		t.Errorf("after nested Remove:\n got %q\nwant %q", got, want)
	}
}

func TestFlakeActionRemoveMultipleSugarBindings(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	src := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.dead.url = \"github:x/dead\";\n" +
		"  inputs.dead.flake = false;\n" +
		"  outputs = { self, nixpkgs }: {};\n" +
		"}\n"
	uri := flakeActionWorkspace(t, handler, src, 1)

	line, char := posOf(t, src, "dead", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+4, nil)

	remove := actionByTitle(t, actions, "Remove input 'dead'")
	edits := editsFor(t, remove, uri)
	if len(edits) != 2 {
		t.Fatalf("remove edits = %d, want 2 (one per sugar binding)", len(edits))
	}
	// Edits are sorted descending by start: the later `flake` line first.
	if !protocolRangeLess(edits[1].Range, edits[0].Range) {
		t.Errorf("edits not sorted descending: %+v", edits)
	}
	want := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  outputs = { self, nixpkgs }: {};\n" +
		"}\n"
	if got := applyEdits(t, src, edits); got != want {
		t.Errorf("after multi Remove:\n got %q\nwant %q", got, want)
	}
}

func TestFlakeActionDidYouMeanFollows(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	src := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.home.url = \"github:nix-community/home-manager\";\n" +
		"  inputs.home.inputs.nixpkgs.follows = \"nixpkgz\";\n" +
		"  outputs = { self, nixpkgs, home }: {};\n" +
		"}\n"
	uri := flakeActionWorkspace(t, handler, src, 1)

	line, char := posOf(t, src, "\"nixpkgz\"", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+9, nil)

	change := actionByTitle(t, actions, "Change follows target to 'nixpkgs'")
	if change.Kind != "quickfix" {
		t.Errorf("kind = %q, want quickfix", change.Kind)
	}
	if len(change.Diagnostics) != 1 || change.Diagnostics[0].Code != "dangling-follows" {
		t.Errorf("diagnostics = %+v, want one dangling-follows", change.Diagnostics)
	}
	edits := editsFor(t, change, uri)
	if len(edits) != 1 || edits[0].NewText != "\"nixpkgs\"" {
		t.Fatalf("edits = %+v, want single newText \"nixpkgs\"", edits)
	}
	// Applying the edit replaces the whole quoted string.
	want := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.home.url = \"github:nix-community/home-manager\";\n" +
		"  inputs.home.inputs.nixpkgs.follows = \"nixpkgs\";\n" +
		"  outputs = { self, nixpkgs, home }: {};\n" +
		"}\n"
	if got := applyEdits(t, src, edits); got != want {
		t.Errorf("after did-you-mean:\n got %q\nwant %q", got, want)
	}
}

func TestFlakeActionDidYouMeanPreservesRemainder(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	src := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.home.url = \"github:nix-community/home-manager\";\n" +
		"  inputs.home.inputs.nixpkgs.follows = \"nixpkgz/sub\";\n" +
		"  outputs = { self, nixpkgs, home }: {};\n" +
		"}\n"
	uri := flakeActionWorkspace(t, handler, src, 1)

	line, char := posOf(t, src, "\"nixpkgz/sub\"", 0)
	actions := requestCodeActions(t, handler, uri, line, char, line, char+13, nil)

	change := actionByTitle(t, actions, "Change follows target to 'nixpkgs'")
	edits := editsFor(t, change, uri)
	if len(edits) != 1 || edits[0].NewText != "\"nixpkgs/sub\"" {
		t.Fatalf("edits = %+v, want newText preserving /sub", edits)
	}
}

func TestFlakeActionDidYouMeanNoSuggestionWhenFar(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	// "zzz" is distance >2 from both nixpkgs and home, so no replacement is offered
	// even though the dangling-follows diagnostic is present.
	src := "{\n" +
		"  inputs.nixpkgs.url = \"github:NixOS/nixpkgs\";\n" +
		"  inputs.home.url = \"github:nix-community/home-manager\";\n" +
		"  inputs.home.inputs.nixpkgs.follows = \"zzz\";\n" +
		"  outputs = { self, nixpkgs, home }: {};\n" +
		"}\n"
	uri := flakeActionWorkspace(t, handler, src, 1)

	line, char := posOf(t, src, "\"zzz\"", 0)
	if actions := requestCodeActions(t, handler, uri, line, char, line, char+5, nil); len(actions) != 0 {
		t.Fatalf("actions for distance-3 target = %+v, want none", actions)
	}
}

func TestFlakeActionUsedInputHasNoAction(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	uri := flakeActionWorkspace(t, handler, unusedSugarFlake, 1)

	// nixpkgs is consumed by the outputs formals, so it carries no diagnostic and
	// no remove/add action.
	line, char := posOf(t, unusedSugarFlake, "nixpkgs", 0)
	if actions := requestCodeActions(t, handler, uri, line, char, line, char+7, []string{"quickfix"}); len(actions) != 0 {
		t.Fatalf("actions on used input = %+v, want none", actions)
	}
}

func TestFlakeActionRangeElsewhereHasNoAction(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()
	notifier := &captureNotifier{messages: make(chan publishDiagnosticsParams, 32)}
	handler.SetNotifier(notifier)

	uri := flakeActionWorkspace(t, handler, unusedSugarFlake, 1)

	// The opening `{` line does not overlap the unused-input diagnostic on `dead`.
	if actions := requestCodeActions(t, handler, uri, 0, 0, 0, 1, nil); len(actions) != 0 {
		t.Fatalf("actions for range elsewhere = %+v, want none", actions)
	}
}

func TestFlakeActionAbsentOnNonRootFile(t *testing.T) {
	handler := newTestHandler()
	defer handler.Close()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flake.nix"), "{}")
	other := filepath.Join(root, "other.nix")
	writeFile(t, other, unusedSugarFlake)
	initWorkspace(t, handler, root)
	otherURI := mustURI(t, other)
	openDocument(t, handler, otherURI, unusedSugarFlake)

	line, char := posOf(t, unusedSugarFlake, "dead", 0)
	if actions := requestCodeActions(t, handler, otherURI, line, char, line, char+4, []string{"quickfix"}); len(actions) != 0 {
		t.Fatalf("actions on non-root file = %+v, want none", actions)
	}
}

// flakeActionsAt opens src as the root flake and requests the actions at the
// first occurrence of needle. Code actions compute their own diagnostics, so no
// wait is needed.
func flakeActionsAt(t *testing.T, src, needle string) (string, []CodeAction) {
	t.Helper()
	handler := newTestHandler()
	t.Cleanup(handler.Close)
	handler.SetNotifier(&captureNotifier{messages: make(chan publishDiagnosticsParams, 32)})
	root := t.TempDir()
	flakePath := filepath.Join(root, "flake.nix")
	writeFile(t, flakePath, src)
	initWorkspace(t, handler, root)
	uri := mustURI(t, flakePath)
	openDocument(t, handler, uri, src)
	line, char := posOf(t, src, needle, 0)
	return uri, requestCodeActions(t, handler, uri, line, char, line, char+len(needle), nil)
}

func hasTitle(actions []CodeAction, title string) bool {
	for _, a := range actions {
		if a.Title == title {
			return true
		}
	}
	return false
}

// A missing ';' makes the parser fold the next input into this binding. The
// edit used to delete both, and the damage hid the syntax error.
func TestRemoveInputKeepsNeighbourAfterMissingSemicolon(t *testing.T) {
	for name, src := range map[string]string{
		"sugar": "{\n" +
			"  inputs.dead.url = \"github:x/dead\"\n" +
			"  inputs.hm.url = \"github:x/hm\";\n" +
			"  outputs = { self, hm }: {};\n" +
			"}\n",
		"nested": "{\n" +
			"  inputs = {\n" +
			"    dead.url = \"github:x/dead\"\n" +
			"    hm.url = \"github:x/hm\";\n" +
			"  };\n" +
			"  outputs = { self, hm }: {};\n" +
			"}\n",
		"one of two bindings": "{\n" +
			"  inputs.dead.flake = false;\n" +
			"  inputs.dead.url = \"github:x/dead\"\n" +
			"  inputs.hm.url = \"github:x/hm\";\n" +
			"  outputs = { self, hm }: {};\n" +
			"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, actions := flakeActionsAt(t, src, "dead")
			if hasTitle(actions, "Remove input 'dead'") {
				t.Fatalf("Remove offered on a binding without its ';': %+v", actions)
			}
		})
	}
}

// The column after an emoji differs between runes and UTF-16 units. The edit
// used to run one unit long and take the closing brace.
func TestRemoveInputKeepsCloserAfterEmoji(t *testing.T) {
	src := "{ /* 😀 */ inputs.dead.url = \"x\";}  # tail\n"
	src = strings.Replace(src, "{ /*", "{ outputs = { self }: {}; /*", 1)
	uri, actions := flakeActionsAt(t, src, "dead")
	got := applyEdits(t, src, editsFor(t, actionByTitle(t, actions, "Remove input 'dead'"), uri))
	want := "{ outputs = { self }: {}; /* 😀 */ }  # tail\n"
	if got != want {
		t.Errorf("after Remove:\n got %q\nwant %q", got, want)
	}

	// Alone on its lines, with the emoji inside the binding.
	src = "{\n  inputs.dead = { /* 😀 */ url = \"x\"; };}\n"
	src = strings.Replace(src, "{\n", "{ outputs = { self }: {};\n", 1)
	uri, actions = flakeActionsAt(t, src, "dead")
	got = applyEdits(t, src, editsFor(t, actionByTitle(t, actions, "Remove input 'dead'"), uri))
	want = "{ outputs = { self }: {};\n  }\n"
	if got != want {
		t.Errorf("after Remove:\n got %q\nwant %q", got, want)
	}
}

func TestRemoveInputCRLF(t *testing.T) {
	src := strings.ReplaceAll(unusedSugarFlake, "\n", "\r\n")
	uri, actions := flakeActionsAt(t, src, "dead")
	got := applyEdits(t, src, editsFor(t, actionByTitle(t, actions, "Remove input 'dead'"), uri))
	want := strings.Replace(src, "  inputs.dead.url = \"github:x/dead\";\r\n", "", 1)
	if got != want {
		t.Errorf("after Remove:\n got %q\nwant %q", got, want)
	}
}

func TestAddToOutputsRefusesBrokenFormals(t *testing.T) {
	for _, formals := range []string{"{ self, hm nixpkgs }", "{ self, hm, , }", "{ self, hm"} {
		src := "{\n" +
			"  inputs.dead.url = \"github:x/dead\";\n" +
			"  outputs = " + formals + ": {};\n" +
			"}\n"
		_, actions := flakeActionsAt(t, src, "dead")
		if hasTitle(actions, "Add 'dead' to outputs") {
			t.Errorf("Add offered on broken formals %q", formals)
		}
	}
}

func TestAddToOutputsRefusesKeyword(t *testing.T) {
	for _, tc := range []struct{ input, outputs string }{
		{"or", "{ self }: {}"},
		// A formal may not repeat the name bound by '@'.
		{"dead", "{ self }@dead: {}"},
	} {
		src := "{\n" +
			"  inputs." + tc.input + ".url = \"github:x/dead\";\n" +
			"  outputs = " + tc.outputs + ";\n" +
			"}\n"
		_, actions := flakeActionsAt(t, src, tc.input)
		if hasTitle(actions, "Add '"+tc.input+"' to outputs") {
			t.Errorf("Add offered for input %q on outputs %q", tc.input, tc.outputs)
		}
	}
}
