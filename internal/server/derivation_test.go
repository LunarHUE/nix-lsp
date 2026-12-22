package server

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHoverDerivationAttribute(t *testing.T) {
	const src = `{ stdenv, services, version, lib, ... }:
{
  services.openssh.package = stdenv.mkDerivation {
    pname = "a";
    inherit version;
    mine = 1;
    meta.license = lib.licenses.mit;
    services.openssh.enable = true;
  };
}
`
	handler := newTestHandler()
	defer handler.Close()
	root := t.TempDir()
	initWithDatasets(t, handler, root, optionsFixturePath(t), packagesFixturePath(t))
	uri := mustURI(t, filepath.Join(root, "a.nix"))
	openDocument(t, handler, uri, src)

	pname := hoverValue(t, handler, uri, src, "pname")
	if !strings.HasPrefix(pname, "**pname** `string`") || !strings.Contains(pname, "\n\n---\n\n**pname** — attribute") {
		t.Errorf("pname = %q, want the documentation and then the value", pname)
	}
	line, char := posOf(t, src, "version", 1)
	version := requestHover(t, handler, uri, line, char)
	if version == nil || !strings.HasPrefix(version.Contents.Value, "**version** `string`") || !strings.Contains(version.Contents.Value, "argument of this function") {
		t.Errorf("version = %+v, want the documentation and where it comes from", version)
	} else if want := (protocolRange{Start: protocolPosition{line, char}, End: protocolPosition{line, char + len("version")}}); version.Range != want {
		t.Errorf("range = %+v, want %+v", version.Range, want)
	}
	if text := hoverValue(t, handler, uri, src, "license ="); !strings.Contains(text, "lib.licenses") {
		t.Errorf("license = %q", text)
	}
	if text := hoverValue(t, handler, uri, src, "mine"); !strings.HasPrefix(text, "**mine** — attribute") {
		t.Errorf("mine = %q, want only its value", text)
	}
}

func TestCompletionDerivation(t *testing.T) {
	runSlotCases(t, []slotCase{
		{"attribute", `{ stdenv }: stdenv.mkDerivation { preB▮ }`, []string{"preBuild", "preBuildPhases"}},
		{"set already", `{ stdenv }: stdenv.mkDerivation { preBuild = ""; preB▮ }`, []string{"preBuildPhases"}},
		{"meta", `{ stdenv }: stdenv.mkDerivation { meta = { homep▮ }; }`, []string{"homepage"}},
		{"license", `{ stdenv, lib }: stdenv.mkDerivation { meta.license = lib.licenses.mpl▮; }`, []string{"mpl10", "mpl11", "mpl20", "mplus"}},
		{"license as an attribute", `{ stdenv }: stdenv.mkDerivation { meta.license = { mpl▮ }; }`, nil},
		{"a name in place of a license", `{ stdenv, lib, myOwn }: stdenv.mkDerivation { meta.license = with lib.licenses; [ myO▮ ]; }`, []string{"myOwn"}},
		{"no options in the arguments", `{ config, stdenv, ... }: { environment.x = stdenv.mkDerivation { netw▮ }; }`, nil},
		{"options outside", `{ config, stdenv, ... }: { services.openssh.enable = true; netw▮ }`, []string{"networking"}},
		{"value", `{ stdenv, preBuilt }: stdenv.mkDerivation { src = preB▮; }`, []string{"preBuilt"}},
	})
}

func TestCompletionDerivationItem(t *testing.T) {
	s := newSlotTester(t)
	list, applied := s.complete(t, `{ buildGoModule }: buildGoModule { ven▮dor }`)
	item := itemByLabel(t, list, "vendorHash")
	if !strings.HasSuffix(item.Detail, ", required") || item.SortText != "0vendorHash" || item.Documentation != nil {
		t.Errorf("item = %+v", item)
	}
	if want := `{ buildGoModule }: buildGoModule { vendorHash }`; applied["vendorHash"] != want {
		t.Errorf("applied = %q, want %q", applied["vendorHash"], want)
	}
	if doc := requestResolve(t, s.handler, item).Documentation; doc == nil || !strings.HasPrefix(doc.Value, "**vendorHash**") {
		t.Errorf("documentation = %+v", doc)
	}
	list, _ = s.complete(t, `{ stdenv, lib }: stdenv.mkDerivation { meta = { license = with lib.licenses; mi▮ }; }`)
	if labels := listLabels(list); !slices.Contains(labels, "mit") {
		t.Errorf("licenses = %q", labels)
	}
	if mit := itemByLabel(t, list, "mit"); mit.Kind != completionItemKindValue || mit.Data != nil {
		t.Errorf("mit = %+v", mit)
	}
}
