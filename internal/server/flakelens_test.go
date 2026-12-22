package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

func lenses(s *nixSession, name string) []CodeLens {
	s.t.Helper()
	found, _ := s.handle(lsp.MethodTextDocumentCodeLens, map[string]any{"textDocument": map[string]any{"uri": s.uri(name)}}).([]CodeLens)
	return found
}

func lensTitles(s *nixSession, name string) []string {
	s.t.Helper()
	var titles []string
	for _, l := range lenses(s, name) {
		titles = append(titles, l.Command.Title)
	}
	return titles
}

func hints(s *nixSession, name string, fromLine, toLine int) []InlayHint {
	s.t.Helper()
	found, _ := s.handle(lsp.MethodTextDocumentInlayHint, map[string]any{
		"textDocument": map[string]any{"uri": s.uri(name)},
		"range":        map[string]any{"start": map[string]any{"line": fromLine, "character": 0}, "end": map[string]any{"line": toLine, "character": 0}},
	}).([]InlayHint)
	return found
}

func TestFlakeLens(t *testing.T) {
	s := startFlake(t)
	want := []string{
		"Update all inputs",
		"Update nixpkgs (1a2b3c4 from 43 days ago)",
		"Update disko (abcdef0 from 12 days ago)",
	}
	found := lenses(s, "flake.nix")
	if got := lensTitles(s, "flake.nix"); !slices.Equal(got, want) {
		t.Fatalf("lenses = %q, want %q", got, want)
	}
	if line := found[2].Range.Start.Line; line != 3 {
		t.Errorf("the lens of disko is on line %d", line)
	}
	s.nix.Reply = version("nix (Nix) 2.35.2", nil)
	s.click(found[2].Command)
	if args := lastRun(t, s).Args; args[len(args)-1] != "disko" {
		t.Errorf("clicking ran %q", args)
	}
	if got := lenses(s, "other.nix"); len(got) != 0 {
		t.Errorf("a file that is not the root flake has lenses: %v", got)
	}
}

func TestFlakeInlayHints(t *testing.T) {
	s := startFlake(t)
	found := hints(s, "flake.nix", 0, 99)
	if len(found) != 2 {
		t.Fatalf("hints = %+v, want two", found)
	}
	line, character := posOf(t, nixFlake, `/disko";`, 0)
	want := InlayHint{Position: protocolPosition{Line: line, Character: character + len(`/disko"`)}, Label: "abcdef0 from 12 days ago", PaddingLeft: true}
	if found[1] != want {
		t.Errorf("hint = %+v, want %+v", found[1], want)
	}
	if got := hints(s, "flake.nix", 3, 4); len(got) != 1 {
		t.Errorf("hints of one line = %+v", got)
	}
	if got := hints(s, "other.nix", 0, 99); len(got) != 0 {
		t.Errorf("hints in another file = %+v", got)
	}
	if runs := s.nix.Runs(); len(runs) != 0 {
		t.Errorf("showing the lock ran %v", runs)
	}
}

// The lenses come from the lock file, so the editor has to ask again once it is
// read or changed, and only then.
func TestLockChangeRefreshesLenses(t *testing.T) {
	s := startFlake(t)
	waitUntil(t, "the first refresh", func() bool { return s.editor.called(lsp.MethodWorkspaceCodeLensRefresh) == 1 })
	s.keeper.Touch(s.root + "/flake.lock")
	settle(t, s.Handler)
	writeFile(t, s.root+"/flake.lock", strings.ReplaceAll(nixLock, "abcdef0", "7777777"))
	s.keeper.Touch(s.root + "/flake.lock")
	waitUntil(t, "the second refresh", func() bool { return s.editor.called(lsp.MethodWorkspaceCodeLensRefresh) == 2 })
}

func TestDedupeAction(t *testing.T) {
	s := startFlake(t)
	uri := s.uri("flake.nix")
	const title = `Add disko.inputs.nixpkgs.follows = "nixpkgs"`
	line, character := posOf(t, nixFlake, "disko", 0)
	action := actionByTitle(t, requestCodeActions(t, s.Handler, uri, line, character, line, character, nil), title)
	if action.Edit == nil || len(action.Edit.DocumentChanges) != 1 {
		t.Fatalf("edit = %+v, want one versioned document", action.Edit)
	}
	change := action.Edit.DocumentChanges[0]
	if change.TextDocument.URI != uri || *change.TextDocument.Version != 1 {
		t.Errorf("edit is for %+v", change.TextDocument)
	}
	want := strings.Replace(nixFlake, "/disko\";\n", "/disko\";\n    disko.inputs.nixpkgs.follows = \"nixpkgs\";\n", 1)
	got := applyEdits(t, nixFlake, change.Edits)
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	for name, at := range map[string]string{"nixpkgs": "nixpkgs.url", "outputs": "outputs"} {
		line, character := posOf(t, nixFlake, at, 0)
		if slices.Contains(actionTitles(requestCodeActions(t, s.Handler, uri, line, character, line, character, nil)), title) {
			t.Errorf("offered on %s", name)
		}
	}
	s.change("flake.nix", got, 2)
	if slices.Contains(actionTitles(requestCodeActions(t, s.Handler, uri, line, character, line, character, nil)), title) {
		t.Error("offered again once it is there")
	}
}
