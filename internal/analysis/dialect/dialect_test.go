package dialect

import (
	"runtime"
	"strings"
	"testing"
)

func set(t *testing.T, version string, features ...string) Dialect {
	t.Helper()
	d, err := Parse(version)
	if err != nil {
		t.Fatal(err)
	}
	return d.WithFeatures(features, nil)
}

func TestParse(t *testing.T) {
	for setting, want := range map[string]string{
		"2.18": "Nix 2.18", " 2.18.9 ": "Nix 2.18", "nix-2.31": "Nix 2.31", "Nix 2.31": "Nix 2.31",
		"2.32pre20250901_abc": "Nix 2.32", "lix-2.91": "Lix 2.91", "Lix 2.93.3": "Lix 2.93",
		"determinate-3.11.1": "Determinate Nix 3.11",
	} {
		if d, err := Parse(setting); err != nil || d.Name() != want {
			t.Errorf("Parse(%q) = %s, %v, want %s", setting, d.Name(), err, want)
		}
	}
	for _, setting := range []string{"", "2", "latest", "2.x", "lix", "2.18foo", "auto"} {
		if d, err := Parse(setting); err == nil {
			t.Errorf("Parse(%q) = %s, want an error", setting, d.Name())
		}
	}
}

func TestParseVersionOutput(t *testing.T) {
	for output, want := range map[string]string{
		"nix (Nix) 2.18.9\n": "Nix 2.18",
		"nix (Lix, like Nix) 2.91.3\nSystem type: x86_64-linux\n": "Lix 2.91",
		"nix (Determinate Nix 3.25.0) 2.35.6\n":                   "Determinate Nix 3.25",
		"nix (Nix) 2.32.0pre20250901_deadbee":                     "Nix 2.32",
	} {
		if d, ok := ParseVersionOutput(output); !ok || d.Name() != want {
			t.Errorf("%q: %s, %v, want %s", output, d.Name(), ok, want)
		}
	}
	for _, output := range []string{"", "nix", "nix (Nix)", "nix (Nix) x.y", "bash 5.2"} {
		if d, ok := ParseVersionOutput(output); ok {
			t.Errorf("%q: %s, want nothing", output, d.Name())
		}
	}
}

func TestVerdicts(t *testing.T) {
	builtin := func(name string) func(Dialect) Verdict {
		b, ok := LookupBuiltin(name)
		if !ok {
			t.Fatalf("no builtin %s", name)
		}
		return func(d Dialect) Verdict { return d.Builtin(b) }
	}
	syntax := func(s Syntax) func(Dialect) Verdict {
		return func(d Dialect) Verdict { return d.Syntax(s) }
	}
	unset, _ := Parse("2.30")
	for _, tt := range []struct {
		name string
		d    Dialect
		ask  func(Dialect) Verdict
		want string
	}{
		{"guess", Dialect{}, builtin("warn"), ""},
		{"unknown features", unset, syntax(Pipe), ""},
		{"before the table", set(t, "2.2"), builtin("warn"), ""},
		{"after the table", set(t, "9.9"), builtin("valueSize"), ""},
		{"feature after the table", set(t, "9.9"), syntax(Pipe), "needs the experimental feature 'pipe-operators', which is off in Nix 9.9"},
		{"either feature", set(t, "2.30", "fetch-tree"), builtin("fetchTree"), ""},
		{"other implementation", set(t, "lix-2.93"), builtin("convertHash"), "exists only in Nix, and this is Lix 2.93"},
		{"removed from Lix", set(t, "lix-2.95"), builtin("fetchClosure"), "was removed after Lix 2.94, and this is Lix 2.95"},
		{"base of Determinate", set(t, "determinate-3.0"), builtin("warn"), ""},
		{"own builtin of Determinate", set(t, "determinate-3.0"), builtin("filterAttrs"), "needs Determinate Nix 3.15 or later, and this is Determinate Nix 3.0"},
		{"flakes in Determinate", set(t, "determinate-3.0"), builtin("getFlake"), ""},
		{"builtin only in Determinate", set(t, "2.30"), builtin("filterAttrs"), "exists only in Determinate Nix, and this is Nix 2.30"},
		{"mix in Nix", set(t, "2.30", "pipe-operators"), syntax(PipeMix), "exists only in Lix, and this is Nix 2.30"},
		{"deprecated", set(t, "lix-2.95").WithFeatures(nil, []string{"ancient-let"}), syntax(AncientLet), ""},
		{"added feature", set(t, "2.30").AddFeatures([]string{"pipe-operators"}), syntax(Pipe), ""},
	} {
		if got := tt.ask(tt.d).Reason; got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRequirements(t *testing.T) {
	for name, want := range map[string]string{
		"map":          "",
		"warn":         "Nix 2.23 or later, Lix 2.95 or later",
		"getFlake":     "Nix 2.4 or later with the experimental feature 'flakes', Lix with the experimental feature 'flakes'",
		"valueSize":    "Nix 2.3",
		"fetchClosure": "Nix 2.8 or later with the experimental feature 'fetch-closure', Lix 2.91 to 2.94 with the experimental feature 'fetch-closure'",
	} {
		b, _ := LookupBuiltin(name)
		if got := b.Requirements(); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestTable(t *testing.T) {
	for b := range Builtins() {
		if doc := b.Doc(); strings.Contains(doc, `](./`) || strings.Contains(doc, "@docroot@") || strings.Contains(doc, "](#") {
			t.Errorf("%s links into the manual", b.Name)
		}
		if len(b.spans) == 0 {
			t.Errorf("%s is in no release", b.Name)
		}
	}
	for _, s := range []Syntax{Pipe, PipeMix, PathInterpolation, URLLiteral, AncientLet, Overrides, CRLFString} {
		if len(table().syntax[string(s)]) == 0 {
			t.Errorf("no facts about %s", s)
		}
	}
}

// TestTableSize keeps the parsed table small. The text it points into is part of
// the binary.
func TestTableSize(t *testing.T) {
	var before, after runtime.MemStats
	load := loadTable
	runtime.GC()
	runtime.ReadMemStats(&before)
	kept := load()
	runtime.GC()
	runtime.ReadMemStats(&after)
	size := int(after.HeapAlloc) - int(before.HeapAlloc) + len(tableText)
	t.Logf("%d bytes with the text", size)
	if size > 300_000 {
		t.Errorf("the table takes %d bytes", size)
	}
	runtime.KeepAlive(kept)
}
