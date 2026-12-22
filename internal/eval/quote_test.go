package eval

import (
	"strings"
	"testing"
)

// hostileNames try to leave the string they are put in.
var hostileNames = []string{
	`"; builtins.abort "x`, "${builtins.abort \"x\"}", "a\nb", ":q\n:b x", `\`, `\${x}`, "$${x}", "''", "é\t\r", "#", "a.b",
}

func TestArgumentsStayOnOneLine(t *testing.T) {
	for _, name := range hostileNames {
		got := nixArgument(map[string]any{"path": []string{name}})
		if strings.ContainsAny(got, "\n\r") {
			t.Errorf("%q gives more than one line: %q", name, got)
		}
		body, ok := strings.CutPrefix(got, `(builtins.fromJSON "`)
		if !ok || !strings.HasSuffix(body, `")`) {
			t.Fatalf("%q gives %q", name, got)
		}
		body = strings.TrimSuffix(body, `")`)
		// Nothing inside may end the string or start an interpolation.
		text, ok := unquoteNix(`"` + body + `"`)
		if !ok {
			t.Fatalf("%q: %q does not read back as one string", name, body)
		}
		if strings.Contains(strings.ReplaceAll(body, `\$`, "@"), "${") {
			t.Errorf("%q leaves an interpolation in %q", name, body)
		}
		if !strings.HasPrefix(text, `{"path":[`) {
			t.Errorf("%q reads back as %q", name, text)
		}
	}
}

func TestUnquoteNix(t *testing.T) {
	for in, want := range map[string]string{
		`"a"`: "a", `"a\nb\"c\\d"`: "a\nb\"c\\d", `"\${x} é"`: "${x} é",
	} {
		if got, ok := unquoteNix(in); !ok || got != want {
			t.Errorf("unquoteNix(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{``, `"`, `"a`, `"a"b"`, `x`, `"a\"`} {
		if got, ok := unquoteNix(in); ok {
			t.Errorf("unquoteNix(%q) = %q, want a refusal", in, got)
		}
	}
}
