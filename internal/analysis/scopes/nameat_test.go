package scopes

import (
	"strings"
	"testing"
)

func TestPackageNameAtSelect(t *testing.T) {
	tests := []struct {
		name string
		src  string
		// target is the substring to place the cursor on (its first char); nth
		// selects the occurrence.
		target string
		nth    int
		// wantAttr "" means ok=false is expected.
		wantAttr string
		// wantRange is the covered text of the returned segment range.
		wantRange string
	}{
		// Single-segment select in a list element (the common home.packages shape).
		{"single segment", `{ home.packages = [ pkgs.claude-code ]; }`, "claude-code", 0,
			"claude-code", "claude-code"},

		// Nested chain: path grows as the cursor moves right.
		{"nested interior", `{ x = pkgs.python312Packages.requests; }`, "python312Packages", 0,
			"python312Packages", "python312Packages"},
		{"nested leaf", `{ x = pkgs.python312Packages.requests; }`, "requests", 0,
			"python312Packages.requests", "requests"},

		// The pkgs base is not a hover target.
		{"base itself", `{ x = pkgs.claude-code; }`, "pkgs", 0,
			"", ""},

		// A dynamic segment anywhere on the covered span bails.
		{"dynamic segment", `{ x = pkgs.${name}.foo; }`, "foo", 0,
			"", ""},

		// A non-pkgs base bails.
		{"non-pkgs base", `{ x = lib.mkIf; }`, "mkIf", 0,
			"", ""},

		// A different identifier that only starts with pkgs is not the pkgs base.
		{"lookalike base", `{ x = pkgsCross.foo; }`, "foo", 0,
			"", ""},

		// Another name for the package set, and a name inherited from it.
		{"alias", `{ pkgs }: let p = pkgs; in p.hello`, "hello", 0, "hello", "hello"},
		{"alias of a part", `{ pkgs }: let p = pkgs.gnome; in p.hello`, "hello", 0, "gnome.hello", "hello"},
		{"inherit from", `{ pkgs }: { inherit (pkgs) hello; }`, "hello", 0, "hello", "hello"},
		{"inherited", `{ pkgs }: let inherit (pkgs) hello; in hello`, "hello", 1, "hello", "hello"},
		{"quoted", `{ pkgs }: pkgs."hello"`, "hello", 0, "hello", `"hello"`},

		// The file shows that pkgs is some other set, or leaves it open.
		{"own set", `let pkgs = { hello = 1; }; in pkgs.hello`, "hello", 1, "", ""},
		{"imported", `let pkgs = import ./pkgs.nix; in pkgs.hello`, "hello", 0, "hello", "hello"},

		// The value of a binding says more than its package.
		{"let binding", `{ pkgs }: let hello = pkgs.hello; in hello`, "hello", 2, "", ""},

		// Positions that are not on a select segment.
		{"on value", `{ x = 42; }`, "42", 0,
			"", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, tc.src)
			pos := posAtNth(t, tc.src, tc.target, tc.nth)
			name, ok := Analyze(tree).PackageNameAt(tree, pos)
			attr, r := strings.Join(name.Path, "."), name.Range
			if tc.wantAttr == "" {
				if ok {
					t.Fatalf("PackageNameAt ok = true (attr %q, range %q), want ok=false",
						attr, textAt(tc.src, r))
				}
				return
			}
			if !ok {
				t.Fatalf("PackageNameAt ok = false, want attr %q", tc.wantAttr)
			}
			if attr != tc.wantAttr {
				t.Fatalf("PackageNameAt attr = %q, want %q", attr, tc.wantAttr)
			}
			if got := textAt(tc.src, r); got != tc.wantRange {
				t.Fatalf("PackageNameAt range text = %q, want %q", got, tc.wantRange)
			}
		})
	}
}

func TestPackageNameAtWith(t *testing.T) {
	tests := []struct {
		name   string
		src    string
		target string
		nth    int
		// wantAttr "" means ok=false is expected.
		wantAttr string
	}{
		// A bare, unresolved name in a `with pkgs;` list is a nixpkgs attribute.
		{"with pkgs list member", `with pkgs; [ nodejs go ]`, "go", 0, "go"},

		// A let binding shadows the name: it resolves locally, so it is not a
		// nixpkgs attribute. The body use is the second occurrence of `go`.
		{"shadowed by let", `let go = 1; in with pkgs; go`, "go", 1, ""},

		// No enclosing `with` at all.
		{"no with", `[ go ]`, "go", 0, ""},

		// The subject is a select, not the bare identifier `pkgs`.
		{"with select subject", `with pkgs.python3Packages; requests`, "requests", 0, ""},

		// Nested withs: the inner `with pkgs;` supplies the name even though the
		// outer `with lib;` does not.
		{"nested with pkgs inner", `with lib; with pkgs; go`, "go", 0, "go"},

		// The identifier that is itself the with subject sits in the environment,
		// not the body, so it is not a supplied attribute.
		{"with subject itself", `with pkgs; go`, "pkgs", 0, ""},

		// A builtin resolves via the scope model, so it is never a nixpkgs attr.
		{"builtin under with", `with pkgs; toString`, "toString", 0, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, tc.src)
			file := Analyze(tree)
			pos := posAtNth(t, tc.src, tc.target, tc.nth)
			name, ok := file.PackageNameAt(tree, pos)
			attr, r := strings.Join(name.Path, "."), name.Range
			if tc.wantAttr == "" {
				if ok {
					t.Fatalf("PackageNameAt ok = true (attr %q, range %q), want ok=false",
						attr, textAt(tc.src, r))
				}
				return
			}
			if !ok {
				t.Fatalf("PackageNameAt ok = false, want attr %q", tc.wantAttr)
			}
			if attr != tc.wantAttr {
				t.Fatalf("PackageNameAt attr = %q, want %q", attr, tc.wantAttr)
			}
			if got := textAt(tc.src, r); got != tc.wantAttr {
				t.Fatalf("PackageNameAt range text = %q, want %q", got, tc.wantAttr)
			}
		})
	}
}
