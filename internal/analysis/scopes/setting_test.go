package scopes

import (
	"fmt"
	"strings"
	"testing"
)

func TestModulesOf(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"names", `{ lib, ... }: { config.a = { b.c = 1; "d" = "x"; }; options.a.e = 1; imports = [ ./x.nix ]; }`,
			"a.b.c 1 100, a.d \"x\" 100, load ./x.nix"},
		{"wrappers", `{ lib, ... }: { a.b = lib.mkIf true (lib.mkForce 2); a.c = lib.mkForce { d = 1; }; a.e = lib.mkBefore [ ]; }`,
			"a.b 2 50 if, a.c 50 group, a.c.d 1 50, a.e [ ] 100"},
		{"nested priorities", `{ lib, ... }: { a.b = lib.mkForce (lib.mkDefault 2); }`, "a.b 2 0"},
		{"shadowed function", `{ mkForce, ... }: { a.b = mkForce 2; }`, "a.b 0"},
		{"merged", `{ lib, ... }: { config = lib.mkMerge [ { a.b = 1; } (lib.mkIf true { a.b = lib.mkOverride 7 2; }) ]; }`,
			"a.b 1 100, a.b 2 7 if"},
		{"loads", `{ lib, x, ... }: { imports = [ ./a.nix ] ++ lib.optional x ./b.nix ++ (if x then [ ./c.nix ] else [ ./d.nix ]); }`,
			"load ./a.nix, load ./b.nix if, load ./c.nix if, load ./d.nix if"},
		{"other modules", `{ nodes.x = { a.b = 1; }; a.b = 2; }`, "other a.b 1 100, a.b 2 100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, tc.src)
			modules := analyze(t, tc.src).ModulesOf(tree)
			var got []string
			add := func(module int, when []Choice, words ...string) {
				if module != WholeFile {
					words = append([]string{"other"}, words...)
				}
				if len(when) > 0 {
					words = append(words, "if")
				}
				got = append(got, strings.Join(words, " "))
			}
			for _, s := range modules.Settings {
				words := []string{strings.Join(s.Loc, ".")}
				if s.Value != "" {
					words = append(words, s.Value)
				}
				words = append(words, fmt.Sprint(s.Priority))
				if s.Group {
					words = append(words, "group")
				}
				add(s.Module, s.When, words...)
			}
			for _, l := range modules.Loads {
				add(l.Module, l.When, "load", l.Literal)
			}
			if got := strings.Join(got, ", "); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
