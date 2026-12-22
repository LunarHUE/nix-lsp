package scopes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// TestCompletionWiths covers the sets that a bare name is completed from.
func TestCompletionWiths(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"with import ./a.nix; with import ./b.nix; na¦", "import ./b.nix, import ./a.nix"},
		{"let a = { x = 1; }; b = { y = 1; }; in with a; with b; na¦", "[y], [x]"},
		{"{ lib }: with lib; with lib; na¦", "lib"},
		{"{ pkgs }: let p = pkgs.gnome; in with p; with pkgs; na¦", "packages, packages.gnome"},
		{"with import <nixpkgs> { }; na¦", "packages"},
		{"{ f }: with f 1; na¦", ""},
	} {
		content, _, _ := strings.Cut(tc.source, "¦")
		tree, err := syntax.Parse([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		cctx, _ := CompletionContextAt(Analyze(tree), tree, tree.PositionAt(len(content)))
		var got []string
		for _, set := range cctx.Withs {
			switch set.Kind {
			case OriginImport:
				got = append(got, "import "+set.Import.Expr.Text())
			case OriginValue:
				got = append(got, fmt.Sprint(set.Names))
			case OriginLib:
				got = append(got, strings.Join(append([]string{"lib"}, set.Path...), "."))
			case OriginPackages:
				got = append(got, strings.Join(append([]string{"packages"}, set.Path...), "."))
			}
		}
		if s := strings.Join(got, ", "); s != tc.want {
			t.Errorf("%s: got %q, want %q", tc.source, s, tc.want)
		}
	}
}
