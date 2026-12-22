package diag

import (
	"fmt"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// publishAt parses src, whose finding is marked «like this», and reports whether
// a finding there gets published.
func publishAt(t *testing.T, src string) bool {
	t.Helper()
	start := strings.Index(src, "«")
	src = strings.Replace(src, "«", "", 1)
	end := strings.Index(src, "»")
	src = strings.Replace(src, "»", "", 1)
	tree := parse(t, src)
	if tree.Root().HasError() {
		t.Fatalf("test source does not parse: %s", src)
	}
	r := syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}
	return len(Publish(tree, func() *Guards { return GuardsOf(tree) }, []Finding{New(r, syntax.SeverityWarning, "c", "m")})) == 1
}

func parse(t *testing.T, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestGuardedFindingsAreDropped(t *testing.T) {
	for _, src := range []string{
		// The same path spelled around the finding.
		`«pkgs.foo» or null`,
		`pkgs.«foo» or null`,
		`pkgs.«foo».bar or null`,
		`(pkgs)./* c */«foo» or null`,
		`pkgs."«foo»" or null`,
		// if, both ways round.
		`if pkgs ? foo then pkgs.«foo» else 1`,
		`if pkgs ? "foo" then pkgs.«foo» else 1`,
		`if pkgs ? foo.bar then pkgs.«foo» else 1`,
		`if (/* a */ (pkgs ? foo)) /* b */ then (/* c */ pkgs.«foo») else 1`,
		"if pkgs ? foo # why\nthen pkgs.«foo» else 1",
		`if !(pkgs ? foo) then 1 else pkgs.«foo»`,
		`if !(!(pkgs ? foo)) then pkgs.«foo» else 1`,
		`if !(a && !(pkgs ? foo)) then pkgs.«foo» else 1`,
		`if (pkgs ? foo) == true then pkgs.«foo» else 1`,
		`if pkgs ? foo then { a = [ (f { b = pkgs.«foo»; }) ]; } else 1`,
		`if pkgs ? ${n} then pkgs.«foo» else 1`,
		// Boolean operators.
		`pkgs ? foo && pkgs.«foo».ok`,
		`a && pkgs ? foo && b && pkgs.«foo».ok`,
		`if a && (b && pkgs ? foo) then pkgs.«foo» else 1`,
		`!(pkgs ? foo) || pkgs.«foo».ok`,
		`pkgs ? foo -> pkgs.«foo».ok`,
		`assert pkgs ? foo; pkgs.«foo»`,
		// let between the test and the use.
		`if pkgs ? foo then let a = 1; in pkgs.«foo» else 1`,
		`let ok = pkgs ? foo; in if ok then pkgs.«foo» else 1`,
		`let ok = pkgs ? foo; no = !ok; in if no then 1 else pkgs.«foo»`,
		`let ok = a && pkgs ? foo; in lib.optional (b && ok) pkgs.«foo»`,
		`let foo = pkgs.«foo»; in if pkgs ? foo then foo else 1`,
		`let a = pkgs.«foo»; b = a; in lib.optionals (pkgs ? foo) [ b ]`,
		`rec { ok = pkgs ? foo; x = if ok then pkgs.«foo» else 1; }`,
		// Aliases of the base.
		`let p = pkgs; in if p ? foo then pkgs.«foo» else 1`,
		`let p = pkgs.py; in if pkgs.py ? foo then p.«foo» else 1`,
		`let inherit (pkgs) py; in if pkgs.py ? foo then py.«foo» else 1`,
		`if (f pkgs) ? foo then pkgs.«foo» else 1`,
		// inherit (pkgs).
		`if pkgs ? foo then { inherit (pkgs) a «foo»; } else 1`,
		`if pkgs ? foo then let inherit (pkgs) «foo»; in foo else 1`,
		`let inherit (pkgs) «foo»; in if pkgs ? foo then foo else 1`,
		`let foo = pkgs.«foo»; in if pkgs ? foo then { inherit foo; } else 1`,
		// hasAttr.
		`if builtins.hasAttr "foo" pkgs then pkgs.«foo» else 1`,
		`if hasAttr ("foo") (pkgs) then pkgs.«foo» else 1`,
		`if lib.hasAttrByPath [ "foo" "b" ] pkgs then pkgs.«foo» else 1`,
		`if hasAttr n pkgs then pkgs.«foo» else 1`,
		// Files.
		`if builtins.pathExists ./hw.nix then import «./hw.nix» else { }`,
		`lib.optional (pathExists ./hw.nix) «./hw.nix»`,
		`lib.optionals (lib.pathExists ./hw.nix) [ (import «./hw.nix») ]`,
		`lib.mkIf (builtins.pathExists ./hw.nix) (import «./hw.nix»)`,
		`lib.optional (builtins.pathExists (./. + "/hw.nix")) «./hw.nix»`,
		`lib.optional (builtins.pathExists ././hw.nix) «./hw.nix»`,
		`lib.optional (builtins.pathExists ./hw/default.nix) «./hw»`,
		`let hw = ./hw.nix; in if builtins.pathExists hw then import «./hw.nix» else { }`,
		`let hw = «./hw.nix»; in lib.optional (builtins.pathExists hw) hw`,
		`let f = toString ./hw.nix; in if builtins.pathExists f then import «./hw.nix» else { }`,
		`builtins.filter builtins.pathExists [ «./hw.nix» ]`,
		`builtins.filter (p: builtins.pathExists p) [ «./hw.nix» ]`,
		`if (builtins.readDir ./.) ? "hw.nix" then import «./hw.nix» else { }`,
		// Options.
		`lib.optionalAttrs (options ? services.foo) { services.«foo».enable = true; }`,
		`{ config = lib.mkIf (config.services ? foo) { «services.foo».enable = true; }; }`,
	} {
		if publishAt(t, src) {
			t.Errorf("published a guarded finding: %s", src)
		}
	}
}

func TestUnguardedFindingsArePublished(t *testing.T) {
	for _, src := range []string{
		`pkgs.«foo»`,
		`[ pkgs.«foo» (pkgs.foo or 1) ]`,
		`pkgs.bar or pkgs.«foo»`,
		`if pkgs ? bar then pkgs.«foo» else 1`,
		`if other ? foo then pkgs.«foo» else 1`,
		`if pkgs ? foo then 1 else pkgs.«foo»`,
		`if !(pkgs ? foo) then pkgs.«foo» else 1`,
		`if pkgs ? foo then pkgs.foo.«bar» else 1`,
		`[ (pkgs ? foo) pkgs.«foo» ]`,
		`!(pkgs ? foo) && pkgs.«foo».ok`,
		`pkgs ? foo || pkgs.«foo».ok`,
		`let ok = pkgs ? foo; in if ok then 1 else pkgs.«foo»`,
		`let foo = pkgs.«foo»; in foo`,
		`if builtins.pathExists ./a.nix then import «./b.nix» else { }`,
		`if builtins.pathExists ./a then import «./a/b.nix» else { }`,
		`lib.mkIf (!(builtins.pathExists ./a.nix)) (import «./a.nix»)`,
		`{ services.«foo».enable = pkgs ? foo; }`,
		`if pkgs ? foo then { a = «"text"»; } else 1`,
		`if pkgs ? foo then { «inherit» (pkgs) foo; } else 1`,
	} {
		if !publishAt(t, src) {
			t.Errorf("dropped an unguarded finding: %s", src)
		}
	}
}

func TestPublishSortsAndDedupes(t *testing.T) {
	tree := parse(t, "{ a = 1; }")
	at := func(c int) syntax.Range {
		return syntax.Range{Start: syntax.Position{Character: c}, End: syntax.Position{Character: c + 1}}
	}
	got := Publish(tree, func() *Guards { return GuardsOf(tree) }, []Finding{
		New(at(6), syntax.SeverityError, "x", "late"),
		New(at(2), syntax.SeverityWarning, "x", "early", "fix"),
		New(at(2), syntax.SeverityWarning, "x", "again"),
		New(at(2), syntax.SeverityWarning, "y", "other code"),
	})
	var have []string
	for _, p := range got {
		have = append(have, p.Message)
	}
	if want := "early,other code,late"; strings.Join(have, ",") != want {
		t.Fatalf("messages = %v, want %s", have, want)
	}
	if got[0].Severity != syntax.SeverityWarning || got[2].Severity != syntax.SeverityError || len(got[0].Fixes) != 1 {
		t.Fatalf("severity or fixes lost: %+v", got)
	}
}

func TestPublishSilentOnBrokenOrMissingTree(t *testing.T) {
	finding := []Finding{New(syntax.Range{}, syntax.SeverityError, "c", "m")}
	broken := parse(t, "{ a = ; if pkgs ? x then")
	if got := Publish(broken, func() *Guards { return GuardsOf(broken) }, finding); got != nil {
		t.Errorf("broken tree published %v", got)
	}
	if got := Publish(nil, func() *Guards { return GuardsOf(nil) }, finding); got != nil {
		t.Errorf("nil tree published %v", got)
	}
	clean := parse(t, "1")
	if got := Publish(clean, func() *Guards { return nil }, finding); len(got) != 1 {
		t.Errorf("nil guards published %v, want the finding", got)
	}
}

// A name that refers to itself must not loop.
func TestGuardsTerminateOnCycles(t *testing.T) {
	publishAt(t, `let a = b; b = a; in if a ? foo then b.«foo» else a`)
	publishAt(t, `let a = !b; b = !a && c ? d; in if a then pkgs.«foo» else b`)
	publishAt(t, `let a = [ a pkgs.«foo» (pkgs ? foo) ]; in if a then a else a`)
}

// Work must grow in step with the file. Each shape is one that would turn
// quadratic if regions were copied or re-walked: 40,000 levels would then need
// hundreds of millions of steps.
func TestGuardsOfIsLinear(t *testing.T) {
	const n = 4000
	var lets strings.Builder
	for i := range n {
		fmt.Fprintf(&lets, "v%d = v%d && p ? a%d; ", i+1, i, i)
	}
	for name, src := range map[string]string{
		"and chain":  strings.Repeat("p ? a && ", n) + "p.a",
		"let chain":  "let v0 = true; " + lets.String() + "in v0",
		"arguments":  "f" + strings.Repeat(" (p ? a)", n),
		"one name":   "[" + strings.Repeat(" (if v then p.a or 1 else 2)", n) + " ]",
		"wide lists": "[" + strings.Repeat(" p.a", n) + " ]",
	} {
		t.Run(name, func(t *testing.T) {
			tree := parse(t, src)
			if tree.Root().HasError() {
				t.Fatal("the source does not parse")
			}
			allocs := testing.AllocsPerRun(1, func() { GuardsOf(tree) })
			if perItem := allocs / n; perItem > 200 {
				t.Errorf("%.0f allocations per item, want a small constant", perItem)
			}
		})
	}
}
