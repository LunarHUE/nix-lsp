package scopes

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func TestBuiltinAt(t *testing.T) {
	for _, tt := range []struct{ src, want string }{
		{`builtins.wa|rn "a" 1`, "builtins.warn"},
		{`let b = builtins; in b.warn|`, "builtins.warn"},
		{`{ inherit (builtins) ma|p; }`, "builtins.map"},
		{`ma|p f [ ]`, "map"},
		{`__war|n`, "__warn"},
		{`built|ins.map`, "builtins"},
		{`lib.ma|p`, ""},
		{`builtins.x.ma|p`, ""},
		{`let map = 1; in ma|p`, ""},
		{`{ ma|p = 1; }`, ""},
	} {
		at := strings.Index(tt.src, "|")
		tree, err := syntax.Parse([]byte(strings.Replace(tt.src, "|", "", 1)))
		if err != nil {
			t.Fatal(err)
		}
		use, _ := Analyze(tree).BuiltinAt(tree, tree.PositionAt(at))
		if use.Builtin == nil {
			use.Name = ""
		}
		if _, ok := Analyze(tree).BuiltinAt(tree, tree.PositionAt(at)); !ok {
			use.Name = ""
		}
		if use.Name != tt.want {
			t.Errorf("%s: %q, want %q", tt.src, use.Name, tt.want)
		}
	}
}

// TestGlobalsMatchNix compares the dialect of the installed Nix with the names it
// really has. A Nix newer than the table may have more of them.
func TestGlobalsMatchNix(t *testing.T) {
	run := func(name string, args ...string) string {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skip(name + " is not installed")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "NIX_CONFIG=", "NIX_USER_CONF_FILES=/dev/null", "NIX_CONF_DIR="+cmd.Dir, "NIX_STATE_DIR="+cmd.Dir)
		out, err := cmd.Output()
		if err != nil {
			t.Skipf("%s %v: %v", name, args, err)
		}
		return string(out)
	}
	d, ok := dialect.ParseVersionOutput(run("nix", "--version"))
	if !ok {
		t.Skip("unknown nix --version output")
	}
	d = d.WithFeatures(nil, nil)
	out := run("nix-instantiate", "--eval", "--strict", "--expr", `builtins.concatStringsSep " " (builtins.attrNames builtins)`)
	has := map[string]bool{}
	for _, name := range strings.Fields(strings.Trim(strings.TrimSpace(out), `"`)) {
		has[name] = true
		if _, known := dialect.LookupBuiltin(name); !known {
			t.Logf("builtins.%s is not in the table. Run the generator when it is in a release.", name)
		}
	}
	for b := range dialect.Builtins() {
		lacks := d.Builtin(b)
		if has[b.Name] && !lacks.OK() && lacks.Feature == "" {
			t.Errorf("%s has builtins.%s, but the table says it %s", d.Name(), b.Name, lacks.Reason)
		}
		if !has[b.Name] && lacks.OK() && !d.Newer() {
			t.Errorf("%s has no builtins.%s, but the table says it does", d.Name(), b.Name)
		}
	}
}
