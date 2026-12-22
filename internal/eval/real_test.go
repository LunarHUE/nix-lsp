package eval

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fixture is a flake with a hand-written result of the module system, so that no
// test needs nixpkgs or the network.
const fixture = `{
  outputs = { self }: let
    option = type: attrs: { _type = "option"; type = { description = type; }; isDefined = attrs ? value;
      definitionsWithLocations = [ ]; highestPrio = 1500; declarations = [ (self + "/mod.nix") ]; } // attrs;
    def = file: value: { file = self + ("/" + file); inherit value; };
    override = priority: content: { _type = "override"; inherit priority content; };
    options = {
      a = option "string" { loc = [ "a" ]; value = "x\n\"q\" \${y} é"; highestPrio = 50; default = "d";
        definitionsWithLocations = [ (def "host.nix" "x\n\"q\" \${y} é") ]; description = "The a."; };
      unset = option "null or string" { loc = [ "unset" ]; value = null; default = null; };
      broken = option "string" { loc = [ "broken" ]; value = {}.nope; highestPrio = 100;
        definitionsWithLocations = [ (def "host.nix" ({}.nope)) ]; };
      settings = option "attribute set" { loc = [ "settings" ]; highestPrio = 100; value = { port = 1; list = [ 1 2 ]; inner.x = null; };
        definitionsWithLocations = [
          (def "host.nix" { port = override 50 1; list = [ 1 ]; })
          (def "other.nix" { _type = "if"; condition = true; content = { list = [ 2 ]; }; })
          (def "other.nix" { _type = "if"; condition = false; content = { list = [ 3 ]; }; })
        ]; };
      sub = option "submodule" { loc = [ "sub" ]; value = { deep = 1; }; highestPrio = 100;
        valueMeta.configuration.options.deep = option "int" { loc = [ "sub" "deep" ]; value = 1; highestPrio = 1000;
          definitionsWithLocations = [ (def "host.nix" 1) ]; };
        type = { description = "submodule"; getSubOptions = loc: { deep = option "int" { loc = loc ++ [ "deep" ]; }; _module = throw "no"; }; }; };
      password = option "string" { loc = [ "password" ]; value = "hunter2"; highestPrio = 100;
        definitionsWithLocations = [ (def "host.nix" "hunter2") ]; };
      file = option "path" { loc = [ "file" ]; value = ./secret.txt; highestPrio = 100; };
      hidden = option "x" { loc = [ "hidden" ]; internal = true; };
      home-manager.users = option "attribute set of submodule" { loc = [ "home-manager" "users" ]; highestPrio = 100;
        value.me.home.packages = [ (pkg "bat" "1") ];
        valueMeta.attrs.me.configuration.options.programs.git.enable = option "boolean" {
          loc = [ "home-manager" "users" "me" "programs" "git" "enable" ]; value = true; highestPrio = 100;
          definitionsWithLocations = [ (def "home.nix" true) ]; }; };
    } // builtins.listToAttrs (map (name: { inherit name; value = option "int" { loc = [ name ]; value = 7; }; }) names);
    names = builtins.fromJSON (builtins.readFile ./names.json);
    pkg = pname: version: { inherit pname version; name = "${pname}-${version}"; type = "derivation"; };
    host = {
      inherit options;
      config = {
        environment.systemPackages = [ (pkg "git" "2") { name = "tool-1.5"; } (throw "bad package") ];
        users.users.me.packages = [ (pkg "vim" "9") ];
        home-manager.users.me.home.packages = [ (pkg "bat" "1") ];
        system.build.toplevel.drvPath = import ./top.nix;
      };
    };
  in {
    nixosConfigurations = { box = host; } // builtins.listToAttrs (map (name: { inherit name; value = host; }) names);
    homeConfigurations.me = { inherit options; config.home.packages = [ ]; activationPackage.drvPath = "/x.drv"; };
    nixls__lib = throw "an output cannot replace the library";
  };
}
`

// realEngine evaluates the fixture with the installed nix. It skips the test when
// there is none, as in a build of nixls itself.
func realEngine(t *testing.T, dir string) (*Engine, string) {
	t.Helper()
	nix, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("no nix")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, dir)
	names, _ := json.Marshal(hostileNames)
	for name, text := range map[string]string{
		"flake.nix": fixture, "names.json": string(names), "top.nix": `"/nix/store/top.drv"`,
		"secret.txt": "hunter2", "host.nix": "{ }",
	} {
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if _, err := git(t.Context(), root, args...); err != nil {
			t.Fatal(err)
		}
	}
	e := New(Config{Nix: nix, Root: root, DataDir: t.TempDir(), Memory: 2 << 30, Timeout: time.Minute, Idle: time.Minute})
	t.Cleanup(e.Close)
	if _, err := e.Hosts(t.Context()); err != nil {
		if e.unsafe != nil || strings.Contains(err.Error(), "daemon") || strings.Contains(err.Error(), "store") {
			t.Skipf("this nix cannot evaluate here: %v", err)
		}
		t.Fatal(err)
	}
	return e, root
}

func TestRealOptions(t *testing.T) {
	t.Parallel()
	e, root := realEngine(t, "flake")
	host := filepath.Join(root, "host.nix")
	ask := func(path ...string) *Option {
		t.Helper()
		o, err := e.Option(t.Context(), box, path, host)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	t.Run("set", func(t *testing.T) {
		o := ask("a")
		if o.Value != `"x\n\"q\" \${y} é"` || o.Default != `"d"` || !o.Set || o.Priority != 50 || o.Type != "string" || o.Description != "The a." {
			t.Errorf("got %+v", o)
		}
		if len(o.Definitions) != 1 || o.Definitions[0].File != host || o.Declarations[0] != "./mod.nix" {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("not set", func(t *testing.T) {
		if o := ask("unset"); o.Set || o.Value != "null" || o.Default != "null" || len(o.Definitions) != 0 {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("value that fails", func(t *testing.T) {
		if o := ask("broken"); o.Value != "" || !strings.Contains(o.ValueError, "nope") || len(o.Definitions) != 1 || o.Definitions[0].File != host {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("inside a value", func(t *testing.T) {
		o := ask("settings", "port")
		if o.Value != "1" || len(o.Definitions) != 1 || o.Definitions[0].Priority != 50 || !o.Set {
			t.Errorf("got %+v", o)
		}
		if o := ask("settings", "list"); len(o.Definitions) != 2 || o.Definitions[1].Name != "./other.nix" || o.Definitions[1].Value != "[ 2 ]" {
			t.Errorf("got %+v", o)
		}
		if o := ask("settings", "nope"); o != nil {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("inside a submodule", func(t *testing.T) {
		if o := ask("sub", "deep"); o.Type != "int" || o.Priority != 1000 || len(o.Definitions) != 1 {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("secrets", func(t *testing.T) {
		if o := ask("password"); strings.Contains(o.Value+o.Definitions[0].Value, "hunter2") || o.Definitions[0].File != host {
			t.Errorf("got %+v", o)
		}
		if o := ask("file"); strings.Contains(o.Value, "hunter2") || !strings.HasSuffix(o.Value, "/secret.txt") {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("home-manager", func(t *testing.T) {
		o, err := e.Option(t.Context(), box, []string{"programs", "git", "enable"}, filepath.Join(root, "home.nix"))
		if err != nil || o == nil || o.Prefix != 3 || o.Path[2] != "me" || o.Value != "true" {
			t.Errorf("got %+v, %v", o, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if o := ask("nope", "x"); o != nil {
			t.Errorf("got %+v", o)
		}
	})
	t.Run("hostile names", func(t *testing.T) {
		for _, name := range hostileNames {
			o, err := e.Option(t.Context(), Host{"nixosConfigurations", name}, []string{name}, "")
			if err != nil || o == nil || o.Value != "7" {
				t.Errorf("%q gives %+v, %v", name, o, err)
			}
		}
	})
}

func TestRealPathWithSpecialCharacters(t *testing.T) {
	t.Parallel()
	e, root := realEngine(t, "a \"b\" ${x} #y?z^w%20'\n;")
	o, err := e.Option(t.Context(), box, []string{"a"}, "")
	if err != nil || o == nil || o.Definitions[0].File != filepath.Join(root, "host.nix") {
		t.Errorf("got %+v, %v", o, err)
	}
}

func TestRealCheck(t *testing.T) {
	t.Parallel()
	e, root := realEngine(t, "flake")
	if err := e.Check(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(root, "top.nix")
	for _, c := range []struct{ text, message string }{
		{"let x = 1;\nin throw \"boom\"", "boom"},
		{"let x = 1;\nin missing", "undefined variable 'missing'"},
		{"let x = 1;\nin builtins.readFile /etc/passwd", "access to absolute path '/etc/passwd' is forbidden in pure evaluation mode"},
	} {
		if err := os.WriteFile(top, []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if !e.Refresh(t.Context()) {
			t.Fatal("the change was missed")
		}
		var failure *Error
		if err := e.Check(t.Context(), box); !errors.As(err, &failure) || !strings.Contains(failure.Message, c.message) ||
			failure.File != top || failure.Line != 2 || failure.Column != 4 {
			t.Errorf("%s gives %#v", c.text, err)
		}
	}
	// Building is off, also for a value that needs a build to be read.
	build := `builtins.readFile (derivation { name = "x"; system = "x86_64-linux"; builder = "/bin/sh"; args = [ "-c" "echo > $out" ]; })`
	if err := os.WriteFile(top, []byte(build), 0o644); err != nil {
		t.Fatal(err)
	}
	e.Refresh(t.Context())
	var failure *Error
	if err := e.Check(t.Context(), box); !errors.As(err, &failure) || !strings.Contains(failure.Trace, "import-from-derivation") {
		t.Errorf("got %#v", err)
	}
}

func TestRealPackages(t *testing.T) {
	t.Parallel()
	e, root := realEngine(t, "flake")
	now, err := e.Packages(t.Context(), box, "")
	if err != nil || len(now) != 4 || now[0] != (Package{"git", "2"}) || now[1] != (Package{"tool", "1.5"}) {
		t.Fatalf("got %v, %v", now, err)
	}
	if rev, _ := e.Head(t.Context()); rev != "" {
		t.Errorf("a commit in an empty repository: %s", rev)
	}
	if _, err := git(t.Context(), root, "-c", "user.name=x", "-c", "user.email=x@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "x"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "flake.nix"), []byte(strings.Replace(fixture, `(pkg "git" "2")`, `(pkg "git" "3")`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.Refresh(t.Context())
	rev, dirty := e.Head(t.Context())
	if rev == "" || !dirty {
		t.Fatalf("head %q, dirty %v", rev, dirty)
	}
	if now, err = e.Packages(t.Context(), box, ""); err != nil || now[0].Version != "3" {
		t.Errorf("now %v, %v", now, err)
	}
	if old, err := e.Packages(t.Context(), box, rev); err != nil || old[0].Version != "2" {
		t.Errorf("before %v, %v", old, err)
	}
}

func TestRealOptionList(t *testing.T) {
	t.Parallel()
	e, _ := realEngine(t, "flake")
	r, err := e.OptionList(t.Context(), box)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	text, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]struct {
		Type         string
		Loc          []string
		Declarations []string
	}
	if err := json.Unmarshal(text, &got); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	if got["sub.deep"].Type != "int" || got["a"].Declarations[0] != "./mod.nix" || len(got["settings"].Loc) != 1 {
		t.Errorf("got %v", got)
	}
	if _, ok := got["hidden"]; ok {
		t.Error("lists an internal option")
	}
	if len(got) != 9+len(hostileNames) {
		t.Errorf("%d options", len(got))
	}
}

// It does not run in parallel. Its nix grows to 450 MB, more than that of any other
// test, and the signals are to come at the moments chosen here.
func TestRealInterruptions(t *testing.T) {
	e, _ := realEngine(t, "flake")
	host := Host{"nixosConfigurations", "box"}
	done := make(chan struct{})
	var ended atomic.Int32
	go func() {
		defer close(done)
		for range 15 {
			// A signal may come at any moment, also when nix has just answered.
			_, err := run(e, e.now(t.Context()), priorityList, func(ctx context.Context, s *session) (int, error) {
				var n int
				err := s.ask(ctx, "builtins.foldl' builtins.add 0 (builtins.genList (x: x) 700000)", &n)
				if err == nil && n != 244999650000 {
					t.Errorf("a wrong answer: %d", n)
				}
				return n, err
			})
			if err != nil {
				t.Error(err)
			}
			ended.Add(1)
		}
	}()
	// An interrupted sum starts again. On a busy machine none may ever end between
	// two questions, so the pauses grow when all seven were too short.
	pause := time.Millisecond
	before, tries := int32(0), 0
	for i := 0; ; i++ {
		if now := ended.Load(); now != before {
			before, tries = now, 0
		} else if tries++; tries > 7 {
			pause, tries = pause*3/2, 0
		}
		select {
		case <-done:
			t.Logf("%d questions, the last pauses were from %v", i, 100*pause)
			return
		case <-time.After(time.Duration(100+i%7*9) * pause):
		}
		if _, err := e.Option(t.Context(), host, []string{"probe", strconv.Itoa(i)}, ""); err != nil {
			t.Fatal(err)
		}
	}
}
