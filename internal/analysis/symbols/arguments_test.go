package symbols

import "testing"

func TestTakesMore(t *testing.T) {
	for src, want := range map[string]bool{
		"{ config, lib, ... }: { }":            false,
		"{ config, lib, cfg, ... }: { }":       true,
		"{ cfg }: { }":                         true,
		"# text\n{ lib, cfg ? { a = 1; } }: 1": true,
		"{ lib ? { x = [ y ]; }, ... }: 1":     false,
		"{ ... }@args: 1":                      true,
		"args@{ ... }: 1":                      true,
		"cfg: 1":                               true,
		"config: 1":                            false,
		"config: { cfg }: 1":                   true,
		"{ lib }: { cfg }: 1":                  true,
		"({ cfg }: 1)":                         true,
		"{ a = 1; }":                           false,
		"{ imports = [ ./a.nix ]; }":           false,
		"{ }":                                  false,
		"{ inherit a; }":                       false,
		"let a = 1; in a":                      false,
		"":                                     false,
		"{":                                    false,
		"x":                                    false,
	} {
		if got := TakesMore([]byte(src)); got != want {
			t.Errorf("TakesMore(%s) = %v", src, got)
		}
	}
}

func TestLoadWords(t *testing.T) {
	for _, tc := range []struct {
		src  string
		word Word
		want bool
	}{
		{`import (root + "/lib/go.nix")`, PathWord("go.nix"), true},
		{`import (root + "/lib/go.nix")`, PathWord("lib"), true},
		{`callPackage "${root}/lib" { }`, PathWord("lib"), true},
		{`[ "a/b.nix" ]`, PathWord("b.nix"), true},
		{`{ a = "/x/bin/y"; }`, PathWord("y"), false},
		{"./hosts/${name}", Computed, true},
		{`./hosts + "/${name}"`, Computed, true},
		{`{ a = "${name}"; }`, Computed, false},
		{"./hosts", Computed, false},
	} {
		if got := WordsOf([]byte(tc.src)).Has(tc.word); got != tc.want {
			t.Errorf("%s: %v", tc.src, got)
		}
	}
}
