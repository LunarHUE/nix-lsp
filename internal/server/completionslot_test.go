package server

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const cursorMark = "▮"

// slotTester opens one document after another in a workspace with both fixture
// datasets loaded.
type slotTester struct {
	handler *Handler
	root    string
	opened  int
	file    string // the name of the file, if not a new one each time
}

func newSlotTester(t *testing.T) *slotTester {
	t.Helper()
	return newSlotTesterAt(t, optionsFixturePath(t))
}

// newSlotTesterWith has the options written in optionsJSON.
func newSlotTesterWith(t *testing.T, optionsJSON string) *slotTester {
	t.Helper()
	path := filepath.Join(t.TempDir(), "options.json")
	writeFile(t, path, optionsJSON)
	return newSlotTesterAt(t, path)
}

func newSlotTesterAt(t *testing.T, optionsPath string) *slotTester {
	t.Helper()
	s := &slotTester{handler: NewHandler(), root: t.TempDir()}
	t.Cleanup(s.handler.Close)
	initWithDatasets(t, s.handler, s.root, optionsPath, packagesFixturePath(t))
	return s
}

// complete asks for completion at the cursor mark in src. It returns the list and
// the source with every item applied, by label.
func (s *slotTester) complete(t *testing.T, src string) (*CompletionList, map[string]string) {
	t.Helper()
	i := strings.Index(src, cursorMark)
	if i < 0 {
		t.Fatalf("no cursor in %q", src)
	}
	src = src[:i] + src[i+len(cursorMark):]
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	s.opened++
	name := s.file
	if name == "" {
		name = fmt.Sprintf("slot%d.nix", s.opened)
	}
	uri := mustURI(t, filepath.Join(s.root, name))
	openDocument(t, s.handler, uri, src)
	pos := tree.PositionAt(i)
	list := requestCompletionList(t, s.handler, uri, pos.Line, pos.Character)
	applied := map[string]string{}
	if list != nil {
		for _, item := range list.Items {
			if item.TextEdit == nil {
				t.Fatalf("%q: item %q has no text edit", src, item.Label)
			}
			r := item.TextEdit.Range
			from := tree.OffsetAt(syntax.Position{Line: r.Start.Line, Character: r.Start.Character})
			to := tree.OffsetAt(syntax.Position{Line: r.End.Line, Character: r.End.Character})
			applied[item.Label] = src[:from] + item.TextEdit.NewText + src[to:]
		}
	}
	return list, applied
}

type slotCase struct {
	name, src string
	want      []string // labels, in any order. nil means a null response.
}

func runSlotCases(t *testing.T, cases []slotCase) {
	t.Helper()
	newSlotTester(t).run(t, cases)
}

func (s *slotTester) run(t *testing.T, cases []slotCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			list, _ := s.complete(t, tc.src)
			got := listLabels(list)
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s\n got %v\nwant %v", tc.src, got, want)
			}
		})
	}
}

func TestCompletionOptionNameSlots(t *testing.T) {
	firewall := []string{"allowedTCPPorts", "enable"}
	runSlotCases(t, []slotCase{
		{"blank after brace", "{ config, ... }: { networking.firewall = { ▮ }; }", firewall},
		{"blank after semicolon", "{ config, ... }: { networking.firewall = { enable = true; ▮ }; }", []string{"allowedTCPPorts"}},
		{"partly typed after semicolon", "{ config, ... }: { networking = { firewall = { enable = true; al▮ }; }; }", []string{"allowedTCPPorts"}},
		{"partly typed after brace", "{ config, ... }: { networking.firewall = { al▮ }; }", []string{"allowedTCPPorts"}},
		{"set above and below", "{ config, ... }: { networking.firewall = { ▮\n enable = true; }; }", []string{"allowedTCPPorts"}},
		{"group offered again", "{ config, ... }: { networking = { firewall.enable = true; fi▮ }; }", []string{"firewall"}},
		{"group defined as a set", "{ config, ... }: { networking = { firewall = { }; hostId = \"a\"; ▮ }; }", []string{"firewall", "wireguard"}},
		{"after a dot, sibling taken", "{ config, ... }: { networking.firewall.enable = true; networking.firewall.▮ }", []string{"allowedTCPPorts"}},
		{"top level with a letter", "{ config, ... }: { time.timeZone = \"a\"; ne▮ }", []string{"networking"}},
		{"top level blank", "{ config, ... }: { time.timeZone = \"a\"; ▮ }", nil},

		{"config wrapper", "{ config, ... }: { config = { networking.firewall = { enable = true; ▮ }; }; }", []string{"allowedTCPPorts"}},
		{"config wrapper top with a letter", "{ config, ... }: { config = { ne▮ }; }", []string{"networking"}},
		{"mkIf", "{ config, lib, ... }: { networking.firewall = lib.mkIf config.a.b { enable = true; ▮ }; }", []string{"allowedTCPPorts"}},
		{"mkIf with a call as condition", "{ config, lib, ... }: { config = lib.mkIf (config.a && !(f { x = 1; })) { networking.firewall = { ▮ }; }; }", firewall},
		{"mkIf inside a condition", "{ config, lib, ... }: { networking.firewall = lib.mkIf (f { ▮ }) { }; }", nil},
		{"mkMerge", "{ config, lib, ... }: { networking.firewall = lib.mkMerge [ { enable = true; } { ▮ } ]; }", firewall},
		{"mkMerge of mkIf", "{ config, lib, ... }: { config = lib.mkMerge [ (lib.mkIf true { networking.firewall = { enable = true; ▮ }; }) ]; }", []string{"allowedTCPPorts"}},
		{"with lib and mkIf", "{ config, lib, ... }: with lib; { networking.firewall = mkIf true { ▮ }; }", firewall},
		{"mkForce", "{ config, lib, ... }: { networking.firewall = lib.mkForce { ▮ }; }", firewall},
		{"let before the set", "{ config, ... }: let a = { b = 1; }; in { networking.firewall = { ▮ }; }", firewall},
		{"submodule name", "{ config, ... }: { systemd.services.foo = { ▮ }; }", []string{"description", "serviceConfig"}},
		{"submodule name, quoted", "{ config, ... }: { systemd.services.\"foo@1\" = { description = \"é\"; ▮ }; }", []string{"serviceConfig"}},
		{"quoted segments", "{ config, ... }: { \"networking\".\"firewall\" = { \"enable\" = true; ▮ }; }", []string{"allowedTCPPorts"}},

		{"missing semicolon further on", "{ config, ... }: { networking.firewall = { enable = true; ▮\n allowedTCPPorts = [ 1 ] }; }", nil},
		{"missing braces", "{ config, ... }: {\n networking.firewall = {\n  enable = true;\n  ▮", []string{"allowedTCPPorts"}},
		{"half-typed neighbour", "{ config, ... }: { networking.firewall = { ena\n }; services.openssh = { ▮ }; }", []string{"enable", "settings"}},
		{"CRLF", "{ config, ... }: {\r\n  networking.firewall = {\r\n    enable = true;\r\n    al▮\r\n  };\r\n}\r\n", []string{"allowedTCPPorts"}},
		{"multi-byte before the cursor", "{ config, ... }: { networking.firewall = { enable = \"日本😀\"; al▮ }; }", []string{"allowedTCPPorts"}},
		{"module by option names alone", "{ networking.hostId = \"a\"; time.timeZone = \"b\"; networking.firewall = { ▮ }; }", firewall},
	})
}

func TestCompletionOptionNamesStayOutOfData(t *testing.T) {
	runSlotCases(t, []slotCase{
		{"not a module", "{ networking.firewall = { ▮ }; }", nil},
		{"unknown group", "{ config, ... }: { foo.bar = { ▮ }; }", nil},
		{"unknown group, typed", "{ config, ... }: { foo.bar = { en▮ }; }", nil},
		{"known tail under an unknown head", "{ config, ... }: { foo.networking.firewall = { ▮ }; }", nil},
		{"argument of a function", "{ config, ... }: { networking.firewall = mk { ▮ }; }", nil},
		{"argument at the top", "{ config, pkgs, ... }: { environment.systemPackages = [ (pkgs.mkDerivation { ne▮ }) ]; }", nil},
		{"plain list element", "{ config, ... }: { networking.firewall = [ { ▮ } ]; }", nil},
		{"let binding", "{ config, ... }: let networking = { firewall = { ▮ }; }; in { }", nil},
		{"let name", "{ config, ... }: let ne▮ in { }", nil},
		{"value position", "{ config, ... }: { networking.firewall = { enable = ▮ }; }", []string{"false", "true"}},
		{"value position, typed", "{ config, ... }: { networking.firewall = { enable = al▮; }; }", nil},
		{"line comment", "{ config, ... }: { networking.firewall = { # al▮\n }; }", nil},
		{"block comment", "{ config, ... }: { networking.firewall = { /* al▮ */ }; }", nil},
		{"plain string", "{ config, ... }: { networking.firewall = { a = \"; al▮\"; }; }", nil},
		{"indented string", "{ config, ... }: { networking.firewall = { a = ''\n ; al▮ ''; }; }", nil},
		{"formals", "{ ne▮, config, ... }: { }", nil},
		{"dynamic segment", "{ config, ... }: { networking.${x} = { ▮ }; }", nil},
		{"select on a set", "{ config, ... }: { networking.firewall = { }.▮; }", nil},
	})
}

func TestCompletionInherit(t *testing.T) {
	runSlotCases(t, []slotCase{
		{"packages", "{ pkgs, ... }: { inherit (pkgs) hto▮; }", []string{"htop"}},
		{"packages, no semicolon", "{ pkgs, ... }: { inherit (pkgs) hto▮ }", []string{"htop"}},
		{"packages, set below", "{ pkgs, ... }: { inherit (pkgs) htop hto▮; }", nil},
		{"package group", "{ pkgs, ... }: { inherit (pkgs.python312Packages) re▮; }", []string{"requests"}},
		{"builtins", "{ inherit (builtins) mapA▮; }", []string{"mapAttrs"}},
		{"builtins in a let", "let inherit (builtins) mapAttrs mapA▮; in 1", nil},
		{"config alias", "{ config, ... }: let cfg = config.networking.firewall; in { a = { inherit (cfg) en▮; }; }", []string{"enable"}},
		{"config alias, blank", "{ config, ... }: let cfg = config.networking.firewall; in { a = { inherit (cfg) enable ▮; }; }", []string{"allowedTCPPorts"}},
		{"config alias, unclosed", "{ config, ... }: let cfg = config.networking.firewall; in {\n a = {\n inherit (cfg) en▮", []string{"enable"}},
		{"config path", "{ config, ... }: { a = { inherit (config.networking.firewall) ▮; }; }", []string{"allowedTCPPorts", "enable"}},
		{"set in this file", "let ports = { http = 80; https = 443; ssh.port = 22; }; in { inherit (ports) ▮ }", []string{"http", "https", "ssh"}},
		{"set in this file, listed", "let ports = { http = 80; https = 443; }; in { inherit (ports) http h▮; }", []string{"https"}},
		{"set with quoted names", "let s = { \"a b\" = 1; ac = 2; }; in { inherit (s) a▮; }", []string{"a b", "ac"}},
		{"unknown source", "{ foo }: { inherit (foo) a▮; }", nil},
		{"lib", "{ lib, ... }: { inherit (lib) mapAttrsT▮; }", []string{"mapAttrsToList", "mapAttrsToListRecursive", "mapAttrsToListRecursiveCond"}},
		{"in the source", "{ config, ... }: { inherit (config.networking.▮) a; }", []string{"firewall", "hostId", "wireguard"}},

		{"plain, blank", "{ alpha, beta }: { inherit ▮ }", []string{"alpha", "beta"}},
		{"plain, typed", "{ alpha, beta }: { inherit al▮; }", []string{"alpha"}},
		{"plain, listed", "{ alpha, beta }: { inherit alpha ▮; }", []string{"beta"}},
		{"plain, listed after", "{ alpha, beta }: { inherit ▮ alpha; }", []string{"beta"}},
		{"plain, bound in the set", "{ alpha, beta }: { alpha = 1; inherit ▮; }", []string{"beta"}},
		{"plain, rec set", "{ alpha }: rec { gamma = 1; inherit ▮; }", []string{"alpha"}},
		{"plain, let", "{ alpha }: let gamma = 1; inherit ▮; in gamma", []string{"alpha"}},
		{"plain, outer let", "let gamma = 1; in { inherit ▮; }", []string{"gamma"}},
		{"plain, CRLF and multi-byte", "{ alpha, beta }: {\r\n x = \"日本😀\"; inherit al▮\r\n}\r\n", []string{"alpha"}},
	})
}

// TestCompletionSlotEdits applies the items, since a right label at a wrong range
// still breaks the file.
func TestCompletionSlotEdits(t *testing.T) {
	s := newSlotTester(t)
	for _, tc := range []struct{ src, label, want string }{
		{"{ config, ... }: { networking.firewall = { x = \"日本😀\"; al▮lowed }; }", "allowedTCPPorts",
			"{ config, ... }: { networking.firewall = { x = \"日本😀\"; allowedTCPPorts }; }"},
		{"let s = { \"a b\" = 1; }; in { inherit (s) a▮; }", "a b", "let s = { \"a b\" = 1; }; in { inherit (s) \"a b\"; }"},
		{"{ pkgs }: { inherit (pkgs) ▮; }", "claude-code", "{ pkgs }: { inherit (pkgs) claude-code; }"},
	} {
		_, applied := s.complete(t, tc.src)
		if got := applied[tc.label]; got != tc.want {
			t.Errorf("%s with %q\n got %q\nwant %q", tc.src, tc.label, got, tc.want)
		}
	}
}
