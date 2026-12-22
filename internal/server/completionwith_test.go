package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// has checks that the answer at the mark has every name of want and none of not.
func (s *slotTester) has(t *testing.T, src string, want, not []string) *CompletionList {
	t.Helper()
	list, _ := s.complete(t, src)
	labels := listLabels(list)
	for _, name := range want {
		if !slices.Contains(labels, name) {
			t.Errorf("%s\nlacks %s in %v", src, name, labels)
		}
	}
	for _, name := range not {
		if slices.Contains(labels, name) {
			t.Errorf("%s\noffers %s in %v", src, name, labels)
		}
	}
	return list
}

func TestCompletionUnderWith(t *testing.T) {
	s := newSlotTester(t)
	for _, tc := range []struct {
		name, src string
		want, not []string
	}{
		{"lib", "{ lib, ... }: with lib; { a = mkIf▮; }", []string{"mkIf"}, nil},
		{"lib, one letter", "{ lib, ... }: with lib; { a = o▮; }", []string{"optional", "optionals", "optionalString"}, []string{"openssh"}},
		{"lib.types", "{ lib, ... }: with lib.types; { a = listO▮; }", []string{"listOf"}, []string{"listToAttrs"}},
		{"pkgs.lib", "{ pkgs, ... }: with pkgs.lib; { a = optionalS▮; }", []string{"optionalString"}, nil},
		{"alias of lib", "{ nixpkgs }: let l = nixpkgs.lib; in with l; optionalS▮", []string{"optionalString"}, nil},
		{"builtins", "with builtins; [ (mapA▮) ]", []string{"mapAttrs"}, nil},
		{"nested, through the outer with", "{ lib, ... }: with lib; with types; { a = listO▮; b = 1; }", []string{"listOf"}, nil},
		{"nested, outer names", "{ lib, ... }: with lib; with types; { a = optionalS▮; }", []string{"optionalString"}, nil},
		{"lib and pkgs", "{ lib, pkgs, ... }: with lib; with pkgs; [ ht▮ ]", []string{"htop"}, nil},
		{"lib and pkgs, a lib name", "{ lib, pkgs, ... }: with lib; with pkgs; [ optionalS▮ ]", []string{"optionalString"}, nil},
		{"packages of a group", "{ pkgs, ... }: with pkgs.python312Packages; [ re▮ ]", []string{"requests"}, nil},
		{"local name under pkgs", "{ pkgs, ... }: let hello = 1; in with pkgs; [ hel▮ ]", []string{"hello"}, nil},
		{"meta", "{ lib, stdenv }: stdenv.mkDerivation { meta = with lib; { platforms = optionalS▮; }; }", []string{"optionalString"}, nil},

		{"no semicolon", "{ lib, ... }: with lib; {\n  a = optionalS▮\n  b = 1;\n}", []string{"optionalString"}, nil},
		{"nothing closed", "{ lib, ... }:\nwith lib;\n{\n  a = {\n    b = (optionalS▮", []string{"optionalString"}, nil},
		{"open list", "{ lib, ... }: with lib; { a = [ optionalS▮\n  b = 1; }", []string{"optionalString"}, nil},
		{"half-typed neighbour", "{ lib, ... }: with lib; { a = = 1; b = optionalS▮; }", []string{"optionalString"}, nil},
		{"after an unfinished if", "{ lib, ... }: with lib; { a = if optionalS▮\n}", []string{"optionalString"}, nil},
		{"after an unfinished then", "{ lib, ... }: with lib; { a = if true then optionalS▮\n}", []string{"optionalString"}, nil},
		{"unfinished if above others", "{ lib, ... }: with lib; {\n a = f (if optionalS▮\n b = 1;\n c = 2;\n}", []string{"optionalString"}, nil},
		{"comment between", "{ lib, ... }: with lib; /* with pkgs; */ { a = # note\n optionalS▮; }", []string{"optionalString"}, nil},
		{"in an interpolation", "{ lib, ... }: with lib; { a = \"x ${optionalS▮} y\"; }", []string{"optionalString"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { s.has(t, tc.src, tc.want, tc.not) })
	}
}

func TestCompletionUnderWithStaysOut(t *testing.T) {
	runSlotCases(t, []slotCase{
		{"no with", "{ lib, ... }: { a = optionalS▮; }", nil},
		{"with that ended", "{ lib, ... }: { a = with lib; 1; b = optionalS▮; }", nil},
		{"with in brackets that ended", "{ lib, ... }: [ (with lib; 1) optionalS▮ ]", nil},
		{"the environment itself", "{ lib, ... }: with optionalS▮; 1", nil},
		{"unknown set", "{ foo }: with foo; [ optionalS▮ ]", nil},
		{"lib that is something else", "let lib = { }; in with lib; optionalS▮", nil},
		{"attribute name", "{ lib, ... }: with lib; { optionalS▮ }", nil},
		{"attribute name, second", "{ lib, ... }: with lib; { a = 1; optionalS▮ }", nil},
		{"let name", "{ lib, ... }: with lib; let optionalS▮ in 1", nil},
		{"let name, second", "{ lib, ... }: with lib; let a = 1; optionalS▮", nil},
		{"formal", "{ lib, ... }: with lib; { optionalS▮, b }: 1", nil},
		{"parameter", "{ lib, ... }: with lib; optionalS▮: 1", nil},
		{"tested attribute", "{ lib, ... }: with lib; { a = b ? optionalS▮; }", nil},
		{"attribute of something", "{ lib, ... }: with lib; { a = b.optionalS▮; }", nil},
		{"string", "{ lib, ... }: with lib; { a = \"optionalS▮\"; }", nil},
		{"indented string", "{ lib, ... }: with lib; { a = ''\n optionalS▮\n''; }", nil},
		{"line comment", "{ lib, ... }: with lib; { a = 1; # optionalS▮\n }", nil},
		{"block comment", "{ lib, ... }: with lib; { a = /* optionalS▮ */ 1; }", nil},
		{"nothing typed", "{ lib, ... }: with lib; { a = ▮; }", nil},
	})
}

func TestCompletionUnderWithOrder(t *testing.T) {
	s := newSlotTester(t)
	order := func(t *testing.T, list *CompletionList, names ...string) {
		t.Helper()
		last := ""
		for _, name := range names {
			item := itemByLabel(t, list, name)
			if item.SortText <= last {
				t.Errorf("%s sorts at %q, want it after %q", name, item.SortText, last)
			}
			last = item.SortText
		}
	}
	list := s.has(t, "{ lib, pkgs, ... }: let htz = 1; in with lib; with pkgs; [ ht▮ ]", nil, nil)
	order(t, list, "htz", "htop")
	list = s.has(t, "{ lib, pkgs, ... }: let string = 1; in with lib; with types; [ str▮ ]", nil, nil)
	order(t, list, "string", "str", "strings")

	// A name that is bound here is not the one from the with, wherever that stands.
	list, _ = s.complete(t, "{ lib, ... }: let optionalString = 1; in with lib; [ optionalS▮ ]")
	if got := listLabels(list); !slices.Equal(got, []string{"optionalString"}) || list.Items[0].Data != nil {
		t.Errorf("got %v, want only the local name: %+v", got, list)
	}
	// Both sets have it, and the inner one wins.
	list, _ = s.complete(t, "{ lib, ... }: with lib; with lib.strings; [ optionalS▮ ]")
	item := itemByLabel(t, list, "optionalString")
	if got := strings.Join(item.Data.Path, "."); got != "strings.optionalString" {
		t.Errorf("the item is lib.%s, want the one of the inner with", got)
	}
}

func TestCompletionUnderWithResolves(t *testing.T) {
	s := newSlotTester(t)
	for src, want := range map[string]string{
		"{ lib, ... }: with lib; [ optionalS▮ ]":                 "optionalString",
		"{ lib, ... }: with lib.types; [ listO▮ ]":               "listOf",
		"with builtins; [ mapA▮ ]":                               "mapAttrs",
		"{ lib, pkgs, ... }: with lib; with pkgs; [ claude-c▮ ]": "claude-code",
	} {
		list, _ := s.complete(t, src)
		item := requestResolve(t, s.handler, itemByLabel(t, list, want))
		if item.Documentation == nil || item.Documentation.Value == "" {
			t.Errorf("%s: %s has no documentation", src, want)
		}
	}
}

// A client narrows a finished list itself. When packages are held back until
// there are more letters, or a list was cut, it has to ask again.
func TestCompletionUnderWithIncomplete(t *testing.T) {
	s := newSlotTester(t)
	if list, _ := s.complete(t, "{ lib, pkgs, ... }: with lib; with pkgs; [ h▮ ]"); list == nil || !list.IsIncomplete {
		t.Errorf("one letter under pkgs: got %+v, want an unfinished list", list)
	}
	if list, _ := s.complete(t, "{ lib, ... }: with lib; [ o▮ ]"); list == nil || list.IsIncomplete {
		t.Errorf("one letter under lib: got %+v, want a finished list", list)
	}
	var names strings.Builder
	for i := range completionItemCap + 1 {
		fmt.Fprintf(&names, "name%d = 1; ", i)
	}
	if list, _ := s.complete(t, "let "+names.String()+"in name▮"); list == nil || !list.IsIncomplete || len(list.Items) != completionItemCap {
		t.Errorf("too many local names: want an unfinished list of %d", completionItemCap)
	}
}

// A builtin that the user's Nix lacks comes last and says so, like after
// `builtins.`.
func TestCompletionLibDialect(t *testing.T) {
	s := newSlotTester(t)
	for _, src := range []string{"{ lib }: lib.warn▮", "{ lib }: with lib; warn▮", "{ lib }: { inherit (lib) warn▮; }"} {
		if got := itemByLabel(t, s.has(t, src, nil, nil), "warn"); got.Detail != "" {
			t.Errorf("%s: warn has its own version in lib, got detail %q", src, got.Detail)
		}
	}
	configure(t, s.handler, map[string]any{"nixVersion": "2.18"})
	for _, src := range []string{"{ lib }: lib.conv▮", "{ lib }: with lib; conv▮"} {
		list := s.has(t, src, nil, nil)
		lacking, other := itemByLabel(t, list, "convertHash"), itemByLabel(t, list, "converge")
		if lacking.Detail == "" || lacking.SortText <= other.SortText {
			t.Errorf("%s: got %+v, want the reason and the last place", src, lacking)
		}
	}
}
