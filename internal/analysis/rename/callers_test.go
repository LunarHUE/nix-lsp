package rename

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/edit"
)

// renameIn renames the name at the cursor in one of files, and returns every file
// as it is afterwards.
func renameIn(t *testing.T, files map[string]string, newName string) (map[string]string, error) {
	t.Helper()
	out := maps.Clone(files)
	var target string
	var at int
	for path, src := range files {
		if strings.Contains(src, "|") {
			target = path
			out[path], at = cut(t, src)
		}
	}
	tree, file := analyze(t, out[target])
	symbol, err := Prepare(tree, file, tree.PositionAt(at))
	if err != nil {
		return nil, err
	}
	result, err := symbol.Rename(context.Background(), newName)
	if err != nil {
		return nil, err
	}
	var edits []FileEdit
	if result.Argument != nil {
		edits, err = result.Argument.Callers(context.Background(), Workspace{
			Root:  "/w",
			Paths: slices.Sorted(maps.Keys(out)),
			Read: func(path string) ([]byte, error) {
				if out[path] == "GONE" {
					return nil, fs.ErrNotExist
				}
				return []byte(out[path]), nil
			},
		}, target)
		if err != nil {
			return nil, err
		}
	}
	edits = append(edits, FileEdit{Path: target, Source: []byte(out[target]), Edits: result.Edits})
	for _, file := range edits {
		src, ok := edit.Apply(file.Source, file.Edits)
		if !ok {
			t.Fatalf("%s: edits overlap", file.Path)
		}
		out[file.Path] = string(src)
	}
	return out, nil
}

func TestCallers(t *testing.T) {
	const f = `{ |x, y ? 1 }: x`
	const renamed = `{ n, y ? 1 }: n`
	for _, tt := range []struct {
		name        string
		files, want map[string]string
	}{
		{"import", map[string]string{"/w/f.nix": f, "/w/a.nix": `import ./f.nix { x = 1; }`},
			map[string]string{"/w/f.nix": renamed, "/w/a.nix": `import ./f.nix { n = 1; }`}},
		{"inherit", map[string]string{"/w/f.nix": f, "/w/d/a.nix": `x: (import ../f.nix) { inherit x; }`},
			map[string]string{"/w/f.nix": renamed, "/w/d/a.nix": `x: (import ../f.nix) { n = x; }`}},
		{"variable", map[string]string{"/w/f.nix": f, "/w/a.nix": `let g = import ./f.nix; in [ (g { x = 1; }) (g { x = 2; y = 3; }) ]`},
			map[string]string{"/w/a.nix": `let g = import ./f.nix; in [ (g { n = 1; }) (g { n = 2; y = 3; }) ]`}},
		{"curried", map[string]string{"/w/f.nix": `lib: { |x }: x`, "/w/a.nix": `import ./f.nix { x = 1; } { x = 2; }`},
			map[string]string{"/w/f.nix": `lib: { n }: n`, "/w/a.nix": `import ./f.nix { x = 1; } { n = 2; }`}},
		{"callPackage", map[string]string{"/w/pkgs/f/default.nix": f, "/w/a.nix": `{ pkgs }: pkgs.callPackage ./pkgs/f { x = 1; }`,
			"/w/b.nix": `final: prev: { f = final.callPackage ./pkgs/f/default.nix { x = 2; }; }`},
			map[string]string{"/w/pkgs/f/default.nix": renamed, "/w/a.nix": `{ pkgs }: pkgs.callPackage ./pkgs/f { n = 1; }`,
				"/w/b.nix": `final: prev: { f = final.callPackage ./pkgs/f/default.nix { n = 2; }; }`}},
		{"same directory", map[string]string{"/w/p/default.nix": f, "/w/p/a.nix": `import ./. { x = 1; }`, "/w/p/q/b.nix": `import ../. { x = 1; }`},
			map[string]string{"/w/p/a.nix": `import ./. { n = 1; }`, "/w/p/q/b.nix": `import ../. { n = 1; }`}},
		{"other files", map[string]string{"/w/f.nix": f, "/w/a.nix": `import ./f.nix { x = 1; }`,
			"/w/b.nix": `{ x = import ./g.nix { x = 1; }; src = ./.; y = "${./.}/g.nix"; }`, "/w/c.nix": `{ x = `, "/w/d.nix": "GONE",
			"/w/e.nix": `[ ./. (./. + "/g.nix") ./x/${y}.nix ] # ./f.nix`, "/w/d/f.nix": "1", "/w/d/a.nix": `./f.nix`},
			map[string]string{"/w/a.nix": `import ./f.nix { n = 1; }`}},
		{"no argument passed", map[string]string{"/w/f.nix": `{ |x ? 1 }: x`, "/w/a.nix": `import ./f.nix { }`},
			map[string]string{"/w/f.nix": `{ n ? 1 }: n`}},
	} {
		got, err := renameIn(t, tt.files, "n")
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		for path, src := range tt.files {
			want, changed := tt.want[path]
			if !changed && !strings.Contains(src, "|") {
				want = src
			}
			if want != "" && got[path] != want {
				t.Errorf("%s: %s is\n%s\nwant\n%s", tt.name, path, got[path], want)
			}
		}
	}
}

func TestRefuseCallers(t *testing.T) {
	const f, call = `{ |x ? 1 }: x`, `import ./f.nix { x = 1; }`
	for _, tt := range []struct {
		name, why string
		files     map[string]string
	}{
		{"no caller", "no file", map[string]string{"/w/f.nix": f}},
		{"command line", "command line", map[string]string{"/w/default.nix": f, "/w/a.nix": `import ./. { x = 1; }`}},
		{"flake", "flake", map[string]string{"/w/d/flake.nix": f}},
		{"module", "b.nix", map[string]string{"/w/f.nix": f, "/w/a.nix": call, "/w/b.nix": `{ imports = [ ./f.nix ]; }`}},
		{"passed on", "b.nix", map[string]string{"/w/f.nix": f, "/w/a.nix": call, "/w/b.nix": `import ./f.nix`}},
		{"opaque", "b.nix", map[string]string{"/w/f.nix": f, "/w/a.nix": call, "/w/b.nix": `args: import ./f.nix args`}},
		{"filled in", "callPackage", map[string]string{"/w/f.nix": f, "/w/b.nix": `callPackage ./f.nix { }`}},
		{"overridden", "override", map[string]string{"/w/f.nix": f, "/w/a.nix": `callPackage ./f.nix { x = 1; }`, "/w/b.nix": `p: p.f.override { x = 2; }`}},
		{"captured", "b.nix", map[string]string{"/w/f.nix": f, "/w/a.nix": call, "/w/b.nix": `n: import ./f.nix rec { x = 1; y = n; }`}},
		{"already passed", "already", map[string]string{"/w/f.nix": `{ |x, ... }: x`, "/w/a.nix": `import ./f.nix { x = 1; n = 2; }`}},
		{"itself", "f.nix", map[string]string{"/w/f.nix": `{ |x }: import ./f.nix { x = 1; }`, "/w/a.nix": call}},
		{"broken caller", "syntax error", map[string]string{"/w/f.nix": f, "/w/a.nix": `{ a = import ./f.nix { x = 1; }; b = ; }`}},
		{"computed", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `n: import ./m/${n}.nix`}},
		{"computed name", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `n: import (./m + "/${n}")`}},
		{"appended", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `import (./. + "/m/f.nix")`}},
		{"read directory", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `map g (builtins.readDir ./m)`}},
		{"string path", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `self: import "${self}/m/f.nix"`}},
		{"interpolated path", "b.nix", map[string]string{"/w/m/f.nix": f, "/w/m/a.nix": call, "/w/b.nix": `import "${./m}/f.nix"`}},
	} {
		got, err := renameIn(t, tt.files, "n")
		var refusal Refusal
		if err == nil {
			t.Errorf("%s: got %v, want a refusal", tt.name, got)
		} else if !errors.As(err, &refusal) || !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s: got %q, want it to mention %q", tt.name, err, tt.why)
		}
	}
}

func TestCallersStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reads := 0
	_, err := (&Argument{Name: "x", NewName: "n"}).Callers(ctx, Workspace{
		Root: "/w", Paths: []string{"/w/a.nix", "/w/b.nix", "/w/c.nix"},
		Read: func(string) ([]byte, error) { reads++; cancel(); return []byte("1"), nil },
	}, "/w/f.nix")
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Errorf("got %v after %d reads", err, reads)
	}
}
