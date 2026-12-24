package scopes

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestOptionReads(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`{ config, ... }: config.a.b or 1`, "a.b/2"},
		{`{ config, ... }: let cfg = config.a; in cfg.b.c or 1`, "a.b.c/2"},
		{`{ config, ... }: let inherit (config.a) cfg; in cfg.b or 1`, "a.cfg.b/1"},
		{`{ config, x, ... }: config.a.${x}.b or 1`, "a/1"},
		{`{ config, ... }: (config.a or { }).b or 1`, "a/1"},
		{`{ config, ... }: config.a or config.b or 1`, "a/1 b/1"},
		{`{ config, ... }: config.a`, ""},
		{`{ x, ... }: x.config.a or 1`, ""},
		{`let config = { }; in config.a.b or 1`, ""},
	} {
		tree, err := syntax.Parse([]byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, read := range Analyze(tree).OptionReads(tree) {
			got = append(got, strings.Join(read.Path, ".")+"/"+string(rune('0'+len(read.Names))))
		}
		if got := strings.Join(got, " "); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestNamesInUse(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   bool
	}{
		{`{ a.name = 1; }`, true},
		{`{ name.a = 1; }`, true},
		{`{ inherit name; }`, true},
		{`{ inherit (x) name; }`, true},
		{`let a.name = 1; in a`, true},
		{`x.name`, true},
		{`x ? name.y`, true},
		{`[ "name" ]`, true},
		{`"a.name.b"`, true},
		{`"a.${x}.name"`, true},
		{`let name = 1; in name`, false},
		{`x.name or 1`, false},
		{`x."name" or 1`, false},
		{`x."name"`, true},
		{`{ name }: 1`, false},
		{`{ } # name`, false},
		{`"the name of it"`, false},
		{`{ names = 1; a = "my-name"; }`, false},
	} {
		tree, err := syntax.Parse([]byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		got := NamesInUse(tree, map[string]bool{"name": true, "other": true})
		if names := slices.Collect(maps.Keys(got)); got["name"] != tc.want || len(names) > 1 {
			t.Errorf("%s: got %v, want %v", tc.source, names, tc.want)
		}
	}
}
