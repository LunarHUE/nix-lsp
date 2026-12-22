package flake

import "testing"

func TestLeadingCommentKeepsFlake(t *testing.T) {
	const src = `{ inputs.nixpkgs.url = "github:NixOS/nixpkgs"; outputs = { self }: { }; }`
	for _, tt := range []struct{ name, src string }{
		{"line comment", "# my flake\n" + src},
		{"block comments", "/* a */ /* b */ " + src},
		{"comment and parens", "# c\n(" + src + ")"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := analyze(t, tt.src)
			if inputByName(file, "nixpkgs") == nil || file.Outputs == nil {
				t.Fatalf("inputs = %+v, outputs = %+v, want both found", file.Inputs, file.Outputs)
			}
		})
	}
}
