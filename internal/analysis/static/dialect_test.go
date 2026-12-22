package static

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func mustDialect(t *testing.T, version string, features ...string) dialect.Dialect {
	t.Helper()
	d, err := dialect.Parse(version)
	if err != nil {
		t.Fatal(err)
	}
	return d.WithFeatures(features, nil)
}

func TestDialectDiagnostics(t *testing.T) {
	tests := []struct {
		name, version string
		features      []string
		src           string
		// want is the text each diagnostic covers and its message.
		want []string
	}{
		{name: "newer builtin", version: "2.18", src: `builtins.warn "a" 1`,
			want: []string{"warn: builtins.warn needs Nix 2.23 or later, and this is Nix 2.18"}},
		{name: "present builtin", version: "2.23", src: `builtins.warn "a" 1`},
		{name: "inherited builtin", version: "2.18", src: `{ inherit (builtins) map warn; }`,
			want: []string{"warn: builtins.warn needs Nix 2.23 or later, and this is Nix 2.18"}},
		{name: "builtin under another name", version: "2.18", src: `let b = builtins; in b.warn "a" 1`,
			want: []string{"warn: builtins.warn needs Nix 2.23 or later, and this is Nix 2.18"}},
		{name: "prefixed global", version: "2.18", src: `__warn "a" 1`,
			want: []string{"__warn: __warn needs Nix 2.23 or later, and this is Nix 2.18"}},
		{name: "inherited global", version: "2.18", src: `{ inherit __warn; }`,
			want: []string{"__warn: __warn needs Nix 2.23 or later, and this is Nix 2.18"}},
		{name: "own binding", version: "2.18", src: `let __warn = 1; builtins = { warn = 2; }; in [ __warn builtins.warn ]`},
		{name: "feature off", version: "2.30", src: `builtins.getFlake "x"`,
			want: []string{"getFlake: builtins.getFlake needs the experimental feature 'flakes', which is off in Nix 2.30"}},
		{name: "feature on", version: "2.30", features: []string{"flakes"}, src: `builtins.getFlake "x"`},
		{name: "removed", version: "2.20", src: `builtins.valueSize 1`,
			want: []string{"valueSize: builtins.valueSize was removed after Nix 2.3, and this is Nix 2.20"}},
		{name: "unknown name", version: "2.18", src: `builtins.nope`},
		{name: "default", version: "2.18", src: `builtins.warn or (a: b: b)`},
		{name: "tested with ?", version: "2.18", src: `if builtins ? warn then builtins.warn else a: b: b`},
		{name: "tested with hasAttr", version: "2.18", src: `if builtins.hasAttr "warn" builtins then builtins.warn else a: b: b`},
		{name: "version checked", version: "2.18", src: `if builtins.compareVersions builtins.nixVersion "2.23" >= 0 then builtins.warn else a: b: b`},
		{name: "with", version: "2.18", src: `with { __warn = 1; }; __warn`},

		{name: "pipe off", version: "2.30", src: `1 |> f |> g`,
			want: []string{"|>: the pipe operator needs the experimental feature 'pipe-operators', which is off in Nix 2.30"}},
		{name: "two pipes off", version: "2.30", src: `[ (1 |> f) (g <| 1) ]`, want: []string{
			"|>: the pipe operator needs the experimental feature 'pipe-operators', which is off in Nix 2.30",
			"<|: the pipe operator needs the experimental feature 'pipe-operators', which is off in Nix 2.30"}},
		{name: "pipe too old", version: "2.18", src: `1 |> f`,
			want: []string{"|>: the pipe operator needs Nix 2.24 or later, and this is Nix 2.18"}},
		{name: "pipe on", version: "2.30", features: []string{"pipe-operators"}, src: `1 |> f |> g`},
		{name: "pipe on in Lix", version: "lix-2.91", features: []string{"pipe-operator"}, src: `1 |> f |> g`},
		{name: "url", version: "2.30", features: []string{"no-url-literals"}, src: `https://x.org/a`,
			want: []string{"https://x.org/a: an unquoted URL is turned off by the experimental feature 'no-url-literals'"}},
		{name: "url allowed", version: "2.30", src: `https://x.org/a`},
		{name: "ancient let", version: "lix-2.95", src: `let { body = 1; }`, want: []string{
			"let: a let without in is deprecated and needs the setting 'extra-deprecated-features = ancient-let' in Lix 2.95"}},
		{name: "overrides", version: "lix-2.95", src: `rec { __overrides = { }; }`, want: []string{
			"__overrides: __overrides in a rec set is deprecated and needs the setting 'extra-deprecated-features = rec-set-overrides' in Lix 2.95"}},
		{name: "plain set with __overrides", version: "lix-2.95", src: `{ __overrides = { }; }`},
		{name: "crlf string", version: "lix-2.95", src: "[ ''a\r\nb'' ''c\r\nd'' ]", want: []string{
			"\r\n: a CRLF line ending in a string is deprecated and needs the setting 'extra-deprecated-features = cr-line-endings' in Lix 2.95"}},
		{name: "crlf outside strings", version: "lix-2.95", src: "{\r\n a = 1;\r\n}"},
		{name: "path interpolation", version: "2.3", src: `[ ./${"a"} ~/${"b"} ./c ]`, want: []string{
			`${"a"}: an interpolated path needs Nix 2.4 or later, and this is Nix 2.3`,
			`${"b"}: an interpolated path needs Nix 2.4 or later, and this is Nix 2.3`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree, err := syntax.Parse([]byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			if tree.Root().HasError() {
				t.Fatal("the source does not parse")
			}
			file := scopes.AnalyzeIn(mustDialect(t, tt.version, tt.features...), tree)
			var got []string
			for _, d := range DialectDiagnostics(file, tree) {
				got = append(got, tt.src[tree.OffsetAt(d.Range.Start):tree.OffsetAt(d.Range.End)]+": "+d.Message)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			for _, d := range BindingDiagnostics(file, tree) {
				if d.Code == CodeBadInherit {
					t.Errorf("reported twice: %s", d.Message)
				}
			}
			if got := DialectDiagnostics(scopes.Analyze(tree), tree); len(got) > 0 {
				t.Errorf("a guess reports %v", got)
			}
		})
	}
}

func TestPipeMix(t *testing.T) {
	tree, err := syntax.Parse([]byte(`f <| 1 |> g`))
	if err != nil {
		t.Fatal(err)
	}
	nix := scopes.AnalyzeIn(mustDialect(t, "2.30", "pipe-operators"), tree)
	if got := DialectDiagnostics(nix, tree); len(got) != 1 {
		t.Errorf("Nix: %v, want one diagnostic", got)
	}
	lix := scopes.AnalyzeIn(mustDialect(t, "lix-2.93", "pipe-operator"), tree)
	if got := DialectDiagnostics(lix, tree); len(got) != 0 {
		t.Errorf("Lix: %v, want none", got)
	}
}

// The memory used must grow in step with the file, so nothing may copy the whole
// file, or keep all its strings, once per string.
func TestDialectDiagnosticsMemory(t *testing.T) {
	allocated := func(n int) float64 {
		tree, err := syntax.Parse([]byte("[" + strings.Repeat(` "some text" (builtins.fetchTree { })`, n) + " ]"))
		if err != nil {
			t.Fatal(err)
		}
		file := scopes.AnalyzeIn(mustDialect(t, "2.18"), tree)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		DialectDiagnostics(file, tree)
		runtime.ReadMemStats(&after)
		return float64(after.TotalAlloc - before.TotalAlloc)
	}
	if ratio := allocated(4000) / allocated(1000); ratio > 5 {
		t.Errorf("a file 4 times as long takes %.1f times the memory", ratio)
	}
}
