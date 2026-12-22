package server

import "testing"

func TestCompletionInlineModules(t *testing.T) {
	top := []string{"boot", "environment", "networking", "nix", "services", "system", "systemd", "time", "users"}
	firewall := []string{"allowedTCPPorts", "enable"}
	flake := func(modules string) string {
		return "{ outputs = { nixpkgs, ... }: { nixosConfigurations.x = nixpkgs.lib.nixosSystem { system = \"a\"; modules = " + modules + "; }; }; }"
	}
	runSlotCases(t, []slotCase{
		{"blank in a set", flake("[ { ▮ } ]"), top},
		{"blank in a function", flake("[ ./a.nix ({ pkgs, ... }: { ▮ }) ]"), top},
		{"blank line", flake("[ {\n  time.timeZone = \"a\";\n  ▮\n} ]"), top},
		{"typed", flake("[ { ne▮ } ]"), []string{"networking"}},
		{"nested set", flake("[ { networking = { firewall = { enable = true; ▮ }; }; } ]"), []string{"allowedTCPPorts"}},
		{"after a dot", flake("[ { networking.firewall.▮ } ]"), firewall},
		{"config", flake("[ ({ lib, ... }: { config = lib.mkIf true { networking.firewall = { ▮ }; }; }) ]"), firewall},
		{"let and with", flake("[ ({ lib, ... }: with lib; let a = 1; in { networking.firewall = { ▮ }; }) ]"), firewall},
		{"imports", flake("[ { imports = [ { networking.firewall = { ▮ }; } ]; } ]"), firewall},
		{"second list", flake("[ ./a.nix ] ++ [ { networking.firewall = { ▮ }; } ]"), firewall},
		{"darwin", "{ darwin }: darwin.lib.darwinSystem { modules = [ { ne▮ } ]; }", []string{"networking"}},
		{"home-manager", "{ hm }: hm.lib.homeManagerConfiguration { modules = [ { ne▮ } ]; }", []string{"networking"}},
		{"rec argument", "{ lib }: lib.nixosSystem rec { modules = [ { ne▮ } ]; }", []string{"networking"}},
		{"nothing closed", "{ outputs = { nixpkgs, ... }: {\n  nixosConfigurations.x = nixpkgs.lib.nixosSystem {\n    modules = [\n      {\n        networking.firewall = {\n          ▮", firewall},
		{"half-typed above", flake("[ { time.timeZone = ; ne▮ } ]"), []string{"networking"}},

		{"other argument", "{ lib }: lib.nixosSystem { specialArgs = { ne▮ }; modules = [ ]; }", nil},
		{"list in another argument", "{ lib }: lib.nixosSystem { extraModules = [ { ne▮ } ]; }", nil},
		{"other function", "{ lib }: lib.mkThing { modules = [ { ne▮ } ]; }", nil},
		{"no function", "{ modules = [ { ne▮ } ]; }", nil},
		{"argument inside a module", flake("[ { a = f { ne▮ }; } ]"), nil},
		{"list inside a module", flake("[ { networking.firewall = [ { ▮ } ]; } ]"), nil},
		{"function applied to a set", flake("[ (f { ne▮ }) ]"), nil},
		{"mapped list", flake("map f [ { ne▮ } ]"), nil},
		{"let in a module", flake("[ (let ne▮ in { }) ]"), nil},
		{"formals", flake("[ ({ ne▮, ... }: { }) ]"), nil},
		{"after the list", "{ lib }: lib.nixosSystem { modules = [ { } ]; ne▮ }", nil},
		{"comment", flake("[ { # ne▮\n } ]"), nil},
		{"string", flake("[ { a = \"ne▮\"; } ]"), nil},
	})
}

func TestCompletionListOfSubmodules(t *testing.T) {
	peers := []string{"allowedIPs", "publicKey"}
	s := newSlotTesterWith(t, `{
		"vpn.peers": {"loc": ["vpn", "peers"], "type": "list of (submodule)"},
		"vpn.peers.*.publicKey": {"loc": ["vpn", "peers", "*", "publicKey"], "type": "string"},
		"vpn.peers.*.allowedIPs": {"loc": ["vpn", "peers", "*", "allowedIPs"], "type": "list of string"},
		"vpn.peers.*.mode": {"loc": ["vpn", "peers", "*", "mode"], "type": "one of \"a\", \"b\""},
		"web.hosts.<name>.locations.<name>.root": {"loc": ["web", "hosts", "<name>", "locations", "<name>", "root"], "type": "string"},
		"web.hosts.<name>.locations.<name>.index": {"loc": ["web", "hosts", "<name>", "locations", "<name>", "index"], "type": "string"},
		"vpn.on": {"loc": ["vpn", "on"], "type": "boolean"}
	}`)
	peers = append(peers, "mode")
	s.run(t, []slotCase{
		{"element", "{ config, ... }: { vpn.peers = [ { ▮ } ]; }", peers},
		{"second element", "{ config, ... }: { vpn.peers = [ { publicKey = \"a\"; } { mode = \"a\"; ▮ } ]; }", []string{"allowedIPs", "publicKey"}},
		{"typed", "{ config, ... }: { vpn = { peers = [ { pu▮ } ]; }; }", []string{"publicKey"}},
		{"mkIf and mkMerge", "{ config, lib, ... }: { vpn.peers = lib.mkMerge [ (lib.mkIf true [ { pu▮ } ]) ]; }", []string{"publicKey"}},
		{"nothing closed", "{ config, ... }: {\n vpn.peers = [\n {\n mode = \"a\";\n pu▮", []string{"publicKey"}},
		{"value in an element", "{ config, ... }: { vpn.peers = [ { mode = \"▮\"; } ]; }", []string{"a", "b"}},
		{"set of submodules", "{ config, ... }: { web.hosts.\"x\".locations.\"/\" = { ▮ }; }", []string{"index", "root"}},
		{"set of submodules, nested", "{ config, ... }: { web.hosts = { x = { locations = { \"/\" = { root = \"a\"; ▮ }; }; }; }; }", []string{"index"}},
		{"an instance called *", "{ config, ... }: { web.hosts.\"*\".locations.\"/\" = { ▮ }; }", []string{"index", "root"}},

		{"list where a set belongs", "{ config, ... }: { web.hosts = [ { lo▮ } ]; }", nil},
		{"set where a list belongs, by name", "{ config, ... }: { vpn.on = [ { ▮ } ]; }", nil},
		{"argument in an element", "{ config, ... }: { vpn.peers = [ (f { pu▮ }) ]; }", nil},
		{"list in a list", "{ config, ... }: { vpn.peers = [ [ { pu▮ } ] ]; }", nil},
	})
}

func TestCompletionOptionValues(t *testing.T) {
	bools := []string{"false", "true"}
	runSlotCases(t, []slotCase{
		{"boolean", "{ config, ... }: { networking.firewall.enable = ▮; }", bools},
		{"boolean, no semicolon", "{ config, ... }: {\n networking.firewall.enable = ▮\n}", bools},
		{"boolean, nothing closed", "{ config, ... }: { networking.firewall = { enable = ▮", bools},
		{"boolean, typed", "{ config, ... }: { networking.firewall.enable = t▮; }", []string{"true"}},
		{"boolean, no semicolon, typed", "{ config, ... }: {\n networking.firewall.enable = t▮\n services.openssh.enable = true;\n}", []string{"true"}},
		{"boolean, mkDefault", "{ config, lib, ... }: { networking.firewall.enable = lib.mkDefault ▮; }", bools},
		{"boolean, with a local name", "{ config, ... }: let tr = 1; in { networking.firewall.enable = tr▮; }", []string{"tr", "true"}},
		{"enum", "{ config, ... }: { services.openssh.settings.PermitRootLogin = ▮; }",
			[]string{`"yes"`, `"without-password"`, `"prohibit-password"`, `"forced-commands-only"`, `"no"`, "null"}},
		{"config through a name", "{ config, ... }: let cfg = config.networking.firewall; in { a = cfg.en▮; }", []string{"enable"}},
		{"config through a name, unclosed", "{ config, ... }: let cfg = config.networking.firewall; in {\n a = cfg.▮\n", []string{"allowedTCPPorts", "enable"}},

		{"string option", "{ config, ... }: { system.stateVersion = ▮; }", nil},
		{"unknown option", "{ config, ... }: { foo.enable = ▮; }", nil},
		{"operand", "{ config, ... }: { networking.firewall.enable = a && ▮; }", nil},
		{"condition", "{ config, lib, ... }: { networking.firewall.enable = lib.mkIf ▮; }", nil},
		{"before a value", "{ config, ... }: { networking.firewall.enable = ▮ false; }", nil},
		{"after a value", "{ config, ... }: { networking.firewall.enable = false ▮; }", nil},
		{"let", "{ config, ... }: let networking.firewall.enable = ▮; in { }", nil},
		{"list", "{ config, ... }: { networking.firewall.enable = [ ▮ ]; }", nil},
		{"comment", "{ config, ... }: { networking.firewall.enable = # ▮\n true; }", nil},
	})
	s := newSlotTester(t)
	_, applied := s.complete(t, "{ config, ... }: { services.openssh.settings.PermitRootLogin = ▮; }")
	if got, want := applied[`"no"`], `{ config, ... }: { services.openssh.settings.PermitRootLogin = "no"; }`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
