package server

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestHoverNameSource(t *testing.T) {
	const src = `{ pkgs, lib, config, ... }:
let
  port = 80;
in
{
  a = port;
  b = with pkgs; [ htop unheard ];
  c = with lib; mkIf true toString;
  networking.firewall.enable = config.x;
  d = undefinedName;
}
`
	handler := newTestHandler()
	defer handler.Close()
	root := t.TempDir()
	path := filepath.Join(root, "a.nix")
	writeFile(t, path, src)
	initWithDatasets(t, handler, root, optionsFixturePath(t), packagesFixturePath(t))
	uri := mustURI(t, path)
	openDocument(t, handler, uri, src)
	unsaved := mustURI(t, filepath.Join(root, "new.nix"))
	openDocument(t, handler, unsaved, src)

	link := func(text, line string) string { return "[" + text + "](<" + uri + "#L" + line + ">)" }
	for _, tt := range []struct {
		name  string
		uri   string
		which int
		want  []string // none for no hover
		not   string
	}{
		{"port", uri, 1, []string{"**port** — let binding", "80", "\n\n" + link("let binding on line 3", "3")}, ""},
		{"port", unsaved, 1, []string{"\n\nlet binding on line 3"}, "]("},
		{"port", uri, 0, []string{"**port**"}, "on line"},
		{"config", uri, 1, []string{link("argument of this function", "1")}, ""},
		{"htop", uri, 0, []string{"**htop**", "\n\n" + link("from `with pkgs;` on line 7", "7")}, ""},
		{"unheard", uri, 0, []string{link("from `with pkgs;` on line 7", "7")}, ""},
		{"toString", uri, 0, []string{"toString e"}, "built in"},
		{"enable", uri, 0, []string{"networking.firewall.enable"}, "on line"},
		{"undefinedName", uri, 0, nil, ""},
	} {
		line, char := posOf(t, src, tt.name, tt.which)
		hover := requestHover(t, handler, tt.uri, line, char+1)
		if hover == nil {
			if tt.want != nil {
				t.Errorf("%s %d: no hover", tt.name, tt.which)
			}
			continue
		}
		text := hover.Contents.Value
		if tt.want == nil || tt.not != "" && strings.Contains(text, tt.not) {
			t.Errorf("%s %d: unwanted text in %q", tt.name, tt.which, text)
		}
		for _, want := range tt.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s %d: hover lacks %q:\n%s", tt.name, tt.which, want, text)
			}
		}
	}
}
