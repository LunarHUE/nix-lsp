package scopes

import "testing"

func TestSettingAt(t *testing.T) {
	for _, c := range []struct{ before, name, after, parent string }{
		{"{ a.", "b", " = 1; }", "a"},
		{"{ a = { ", "b", " = 1; }; }", "a"},
		{"{ z.a = c // (d // rec { ", "b", " = 1; }) // e; }", "a"},
		{"{ a = if c then d else mkIf c (mkMerge [ d { ", "b", " = 1; } ]); }", "a"},
		{"let a = with c; let d = 1; in { ", "b", " = 1; }; in a", "a"},
		{"{ a = { ${c} = 1; ", "b", " = 1; }; }", "a"},
		{"c.a.", "b", "", "a"},
		{"{ a = f { ", "b", " = 1; }; }", ""},
		{"{ a = [ { ", "b", " = 1; } ]; }", ""},
		{"{ a = if { ", "b", " = 1; } == c then 1 else 2; }", ""},
		{"{ a = let ", "b", " = 1; in b; }", ""},
		{"{ a.${c}.", "b", " = 1; }", ""},
		{"{ ", "b", " = 1; }", ""},
	} {
		tree := parse(t, c.before+c.name+c.after)
		parent, name, r, ok := SettingAt(tree, tree.PositionAt(len(c.before)))
		if ok != (c.parent != "") || ok && (parent != c.parent || name != c.name || tree.OffsetAt(r.Start) != len(c.before)) {
			t.Errorf("%s: got %q %q %v", c.before+c.name+c.after, parent, name, ok)
		}
	}
}

// TestSettingContextEverywhere cuts and asks at every place, for what half-typed code
// can look like.
func TestSettingContextEverywhere(t *testing.T) {
	const src = "{ a, ... }: { \"b\".${c}.d = mkIf (x == { }) (with y; let e = [ 1 ''f${g}'' ]; in rec { inherit (h) i; j.k = \"l${\"m\"}\"; }) // { n = if o then { p = 1; } else { }; }; /* q */ r = mkMerge [ { s.t = \"u\"; } ]; }\n"
	known := func(name string) bool { return name != "" }
	found := 0
	for i := range len(src) + 1 {
		for _, text := range []string{src, src[:i], src[i:]} {
			tree := parse(t, text)
			for _, at := range []int{0, min(i, len(text)), len(text)} {
				if _, ok := CompletionPlaceAt(tree, tree.PositionAt(at)).Setting(known); ok {
					found++
				}
				SettingAt(tree, tree.PositionAt(at))
			}
		}
	}
	if found == 0 {
		t.Error("nothing found")
	}
}
