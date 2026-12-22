package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/fetchers"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	oldHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	newHash = "sha256-gzTw/v1vj4dOVbpBSJX4J0DwUR6LIyXo7/SuuTJp1kM="
	fetch   = `{ stdenv, fetchurl }:
stdenv.mkDerivation rec {
  version = "1.2";
  src = fetchurl {
    url = "https://example.org/a-${version}.tar.gz";
    hash = "` + oldHash + `";
  };
}
`
	hashTitle = "Update hash (downloads from example.org)"
)

// startHash opens a package whose download has newHash.
func startHash(t *testing.T) *nixSession {
	t.Helper()
	s := startNix(t, map[string]string{"flake.nix": "{ outputs = _: { }; }", "a.nix": fetch})
	s.open("a.nix", fetch, 4)
	stored, err := filepath.Abs("/nix/store/x-source") // with a drive letter on Windows
	if err != nil {
		t.Fatal(err)
	}
	s.nix.Reply = func(context.Context, nixcmd.Command) (string, error) {
		return "0hynd4rbkbplxzl2a8wb3r8z0h17z2alhhdsam78g3vgzpzg0d43\n" + stored + "\n", nil
	}
	return s
}

func (s *nixSession) hashAction() *Command {
	s.t.Helper()
	line, character := posOf(s.t, fetch, "sha256-", 0)
	return actionByTitle(s.t, requestCodeActions(s.t, s.Handler, s.uri("a.nix"), line, character, line, character, nil), hashTitle).Command
}

func TestUpdateHash(t *testing.T) {
	s := startHash(t)
	action := s.hashAction()
	if runs := s.nix.Runs(); len(runs) != 0 {
		t.Fatalf("offering the action ran %v", runs)
	}
	s.click(action)
	got := lastRun(t, s)
	want := "--print-path --name source --type sha256 -- https://example.org/a-1.2.tar.gz"
	if args := strings.Join(got.Args, " "); got.Name != "nix-prefetch-url" || args != want || got.Dir != "/" {
		t.Errorf("ran %+v", got)
	}
	if len(s.editor.edits) != 1 || len(s.editor.edits[0].Edit.DocumentChanges) != 1 {
		t.Fatalf("edits = %+v", s.editor.edits)
	}
	change := s.editor.edits[0].Edit.DocumentChanges[0]
	if change.TextDocument.URI != s.uri("a.nix") || *change.TextDocument.Version != 4 {
		t.Errorf("edit is for %+v", change.TextDocument)
	}
	if got := applyEdits(t, fetch, change.Edits); got != strings.Replace(fetch, oldHash, newHash, 1) {
		t.Errorf("got\n%s", got)
	}
}

func TestUpdateHashAlreadyRight(t *testing.T) {
	s := startHash(t)
	s.change("a.nix", strings.Replace(fetch, oldHash, newHash, 1), 5)
	s.click(s.hashAction())
	s.editor.message(t, "already right")
	if len(s.editor.edits) != 0 {
		t.Errorf("edits = %+v", s.editor.edits)
	}
}

func TestUpdateHashFailures(t *testing.T) {
	t.Run("download", func(t *testing.T) {
		s := startHash(t)
		s.nix.Reply = func(context.Context, nixcmd.Command) (string, error) { return "", errors.New("HTTP error 404") }
		s.click(s.hashAction())
		s.editor.message(t, "HTTP error 404")
	})
	t.Run("editor refuses", func(t *testing.T) {
		s := startHash(t)
		s.editor.refuse = true
		s.click(s.hashAction())
		s.editor.message(t, "did not apply")
	})
	t.Run("changed before", func(t *testing.T) {
		s := startHash(t)
		action := s.hashAction()
		s.change("a.nix", fetch+"\n", 5)
		s.click(action)
		s.editor.message(t, "changed")
		if len(s.nix.Runs()) != 0 {
			t.Error("downloaded for an old version")
		}
	})
	t.Run("changed meanwhile", func(t *testing.T) {
		s := startHash(t)
		reply := s.nix.Reply
		s.nix.Reply = func(ctx context.Context, c nixcmd.Command) (string, error) {
			s.change("a.nix", fetch+"\n", 5)
			return reply(ctx, c)
		}
		s.click(s.hashAction())
		s.editor.message(t, "changed")
		if len(s.editor.edits) != 0 {
			t.Errorf("edits = %+v", s.editor.edits)
		}
	})
}

func TestUpdateHashRefusals(t *testing.T) {
	s := startHash(t)
	line, character := posOf(t, fetch, "sha256-", 0)
	at := map[string]any{"line": line, "character": character}
	outside := mustURI(t, t.TempDir()+"/a.nix")
	openDocument(t, s.Handler, outside, fetch)
	for name, argument := range map[string]any{
		"nothing":     nil,
		"a string":    "https://evil.example.org/",
		"not open":    map[string]any{"uri": s.uri("flake.nix"), "version": 0, "position": at},
		"outside":     map[string]any{"uri": outside, "version": 0, "position": at},
		"no fetcher":  map[string]any{"uri": s.uri("a.nix"), "version": 4, "position": map[string]any{"line": 0, "character": 0}},
		"no position": map[string]any{"uri": s.uri("a.nix"), "version": 4},
	} {
		t.Run(name, func(t *testing.T) { assertInvalidParams(t, s.run(commandUpdateHash, argument)) })
	}
	if runs := s.nix.Runs(); len(runs) != 0 {
		t.Errorf("ran %v", runs)
	}
	if got := requestCodeActions(t, s.Handler, outside, line, character, line, character, nil); len(got) != 0 {
		t.Errorf("offered outside the workspace: %q", actionTitles(got))
	}
}

type fakeBuilds struct {
	trusted bool
	builds  int
}

func (b *fakeBuilds) Trusted(string) bool { return b.trusted }

func (b *fakeBuilds) BuildHash(context.Context, string, []byte, fetchers.HashField) ([]byte, error) {
	b.builds++
	digest, _ := fetchers.ParseDigest(fetchers.SHA256, newHash)
	return digest, nil
}

// Nothing builds in this server. The interface is there for the part that will,
// and only for a project the user trusts.
func TestBuildHashNeedsTrustedBuilder(t *testing.T) {
	source := `{ buildGoModule }: buildGoModule { vendorHash = "` + oldHash + `"; }`
	s := startNix(t, map[string]string{"flake.nix": "{ outputs = _: { }; }", "a.nix": source})
	s.open("a.nix", source, 1)
	_, at := posOf(t, source, "sha256-", 0)
	offer := func() []CodeAction {
		doc, err := s.document(context.Background(), s.uri("a.nix"))
		if err != nil || doc == nil {
			t.Fatal("no document", err)
		}
		return s.updateHashActions(context.Background(), doc, syntax.Range{Start: syntax.Position{Character: at}, End: syntax.Position{Character: at}})
	}
	if got := offer(); len(got) != 0 {
		t.Fatalf("offered without a builder: %q", actionTitles(got))
	}
	builds := &fakeBuilds{}
	s.Handler.nix.builds = builds
	if got := offer(); len(got) != 0 {
		t.Fatalf("offered for an untrusted project: %q", actionTitles(got))
	}
	builds.trusted = true
	s.click(actionByTitle(t, offer(), "Update vendorHash (builds the package)").Command)
	if builds.builds != 1 || len(s.editor.edits) != 1 {
		t.Errorf("%d builds, edits %+v", builds.builds, s.editor.edits)
	}
	if len(s.nix.Runs()) != 0 {
		t.Error("ran a command of its own")
	}
}
