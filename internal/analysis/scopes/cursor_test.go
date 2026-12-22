package scopes

import (
	"fmt"
	"strings"
	"testing"
)

// contextAtBar classifies the cursor marked by '|' in src. It returns the kind
// and path, and the text the completion would replace.
func contextAtBar(t *testing.T, src string) (string, string) {
	t.Helper()
	i := strings.IndexByte(src, '|')
	src = src[:i] + src[i+1:]
	tree := parse(t, src)
	c, ok := CompletionContextAt(Analyze(tree), tree, tree.PositionAt(i))
	if !ok {
		return "none", ""
	}
	replaced := src[tree.OffsetAt(c.Replace.Start):tree.OffsetAt(c.Replace.End)]
	return fmt.Sprintf("%v %s", c.Kind, strings.Join(c.Prefix, ".")), replaced
}

func TestCursorPath(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"comment", "{ networking = { # c\n firewall.| }; }", "OptionPath networking.firewall"},
		{"parens", "{ a = ( { b.| }); }", "OptionPath a.b"},
		{"let body", "{ a = let z = 1; in { b.| }; }", "OptionPath a.b"},
		{"rec, unclosed", "{ a = rec { b = {\n c.|", "OptionPath a.b.c"},
		{"closed sibling", "{ networking = { nat = { x = 1; }; firewall.| }; }", "OptionPath networking.firewall"},
		{"sibling without ;", "{ networking = { nat = { x = 1 }; firewall.| }; }", "OptionPath networking.firewall"},
		{"or", "{ x = pkgs.foo or pkgs.|; }", "PkgAttr "},
		{"or config", "{ x = pkgs.foo or config.networking.|; }", "OptionPath networking"},
		{"let binding", "let a = { b.| }; in a", "none"},
		{"let name", "let pkgs.|", "none"},
		{"quoted segment", "{ a.b = { \"x y\".| }; }", "OptionPath a.b.x y"},
		{"interpolation", "{ a = \"${pkgs.|}\"; }", "PkgAttr "},
		{"inherit from", "{ inherit (pkgs.|) x; }", "PkgAttr "},
		{"formal default", "{ a ? pkgs.|", "PkgAttr "},
		{"select on parens", "{ x = (f).pkgs.|; }", "none"},
		{"function body", "{ a = { pkgs, ... }: { b.| }; }", "OptionPath b"},
		{"call argument", "{ a = mk { b.| }; }", "OptionPath b"},
		{"list element", "{ a = [ { b.| } ]; }", "OptionPath a.[].b"},
		{"after a name without value", "{ foo\n b.| }", "OptionPath b"},
		{"inside a binding whose neighbour lacks ;", "{ x = 1\n a = { b.| }; }", "OptionPath a.b"},
		{"path literal", "{ x = ./foo.| }", "PathEntry ./"},
		{"uri", "{ x = https://foo.|", "none"},
		{"number", "{ x = 1.| }", "none"},
		{"open block comment", "{ a = 1; /* networking.|", "none"},
		{"closed block comment", "{ a = 1; /**/networking.|", "OptionPath networking"},
		{"indented string", "{ a = ''\n networking.|", "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := contextAtBar(t, tc.src); got != tc.want {
				t.Errorf("%q: got %q, want %q", tc.src, got, tc.want)
			}
		})
	}
}

func TestMidWordReplacesSuffix(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"{ x = pkgs.hel|loo; }", "helloo"},
		{"{ networking.fire|wall.enable = 1; }", "firewall"},
		// Nothing typed yet, so the word on the right is not the user's fragment.
		{"{ networking.|firewall = 1; }", ""},
		{"let foobar = 1; in foo|baz", "foobaz"},
	} {
		if kind, got := contextAtBar(t, tc.src); kind == "none" || got != tc.want {
			t.Errorf("%q: %s replaces %q, want %q", tc.src, kind, got, tc.want)
		}
	}
}

func TestValueStringSpan(t *testing.T) {
	for _, tc := range []struct{ name, src, kind, replaced string }{
		{"closed", `{ a.b = "pro|xy"; }`, "ValueString a.b", "proxy"},
		{"unclosed", "{ a.b = \"pro|; c = 1; }", "ValueString a.b", "pro"},
		{"unclosed before another string", "{ a.b = \"pro|;\n c = \"x\"; }", "ValueString a.b", "pro"},
		{"interpolation on the right", `{ a.b = "pro|${x}"; }`, "ValueString a.b", "pro"},
		{"interpolation on the left", `{ a.b = "${x}pro|"; }`, "none", ""},
		{"CRLF", "{ a.b = \"pro|\r\n}", "ValueString a.b", "pro"},
		{"escaped quote", `{ a.b = "pro|\"x"; }`, "ValueString a.b", "pro"},
		{"parens", `{ a.b = ("pro|"); }`, "ValueString a.b", "pro"},
		{"nested", `{ a = { b = "pro|"; }; }`, "ValueString a.b", "pro"},
		{"comparison", `{ x = a == "pro|"; }`, "none", ""},
		{"argument", `{ x = f "pro|"; }`, "none", ""},
		{"let", `let x = "pro|"; in x`, "none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if kind, got := contextAtBar(t, tc.src); kind != tc.kind || got != tc.replaced {
				t.Errorf("%q: got %q replacing %q, want %q replacing %q", tc.src, kind, got, tc.kind, tc.replaced)
			}
		})
	}
}
