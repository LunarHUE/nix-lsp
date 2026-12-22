package dialect

import "testing"

func TestUpdatesByName(t *testing.T) {
	for output, want := range map[string]bool{
		"nix (Nix) 2.18.9":                    false,
		"nix (Nix) 2.19.0":                    true,
		"nix (Nix) 2.35.2":                    true,
		"nix (Lix, like Nix) 2.90.0":          true,
		"nix (Determinate Nix 3.11.0) 2.31.1": true,
		"nix (Determinate Nix 0.1.0) 2.18.1":  false,
	} {
		d, ok := ParseVersionOutput(output)
		if !ok {
			t.Fatalf("%q was not read", output)
		}
		if got := d.UpdatesByName(); got != want {
			t.Errorf("%s: got %v, want %v", output, got, want)
		}
	}
	if (Dialect{}).UpdatesByName() {
		t.Error("an unknown Nix is not known to take names")
	}
}
