package eval

import (
	"encoding/json"
	"strings"
	"testing"
)

func value(t *testing.T, text string) *Value {
	t.Helper()
	var v Value
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

func TestRender(t *testing.T) {
	for _, c := range []struct{ path, value, want string }{
		{"a", `true`, `true`},
		{"a", `null`, `null`},
		{"services.openssh.settings.PasswordAuthentication", `true`, `true`},
		{"a", `12`, `12`},
		{"a", `1.5`, `1.5`},
		{"a", `"x\ny ${z}"`, `"x\ny \${z}"`},
		{"a", `{"_":"list","v":[80,443],"more":0}`, `[ 80 443 ]`},
		{"a", `{"_":"list","v":[],"more":0}`, `[ ]`},
		{"a", `{"_":"list","v":[1],"more":4}`, "[ 1 ... 4 more ]"},
		{"a", `{"_":"attrs","v":[["a b",1],["c",{"_":"attrs","v":[],"more":0}]],"more":0}`, "{\n  \"a b\" = 1;\n  c = { };\n}"},
		{"a", `{"_":"prio","prio":50,"v":"no"}`, `mkForce "no"`},
		{"a", `{"_":"prio","prio":7,"v":1}`, `mkOverride 7 1`},
		{"a", `{"_":"drv","p":"git-2.50"}`, `<derivation git-2.50>`},
		{"a", `{"_":"function"}`, `<function>`},
		{"a", `{"_":"path","p":"/etc/x"}`, `/etc/x`},
		{"a", `{"_":"long","n":4000}`, `<string of 4000 bytes>`},
		{"a", `{"_":"error"}`, `<error>`},
		{"a", `{"_":"cut"}`, `...`},
	} {
		if got := value(t, c.value).Render(strings.Split(c.path, ".")); got != c.want {
			t.Errorf("%s = %s renders as\n%s\nwant\n%s", c.path, c.value, got, c.want)
		}
	}
}

func TestSecretsAreHidden(t *testing.T) {
	const shown = "hunter2"
	for _, c := range []struct {
		path, value string
		hidden      bool
	}{
		{"services.x.password", `"hunter2"`, true},
		{"users.users.me.initialHashedPassword", `"hunter2"`, true},
		{"services.x.secretKey", `"hunter2"`, true},
		{"services.x.settings.api_token", `"hunter2"`, true},
		{"services.x.settings.apiKey", `"hunter2"`, true},
		{"services.x.passwords", `{"_":"list","v":["hunter2"],"more":0}`, true},
		{"services.x.settings", `{"_":"attrs","v":[["security",{"_":"attrs","v":[["secret_key","hunter2"]],"more":0}]],"more":0}`, true},
		{"services.x.password", `{"_":"prio","prio":50,"v":"hunter2"}`, true},
		{"services.x.environment", `{"_":"list","v":["DB_PASSWORD=hunter2"],"more":0}`, true},
		{"services.x.extraConfig", `"password = hunter2"`, true},
		{"services.x.url", `"postgres://me:hunter2@host/db"`, true},
		{"services.x.auth", `"$6$abc$hunter2"`, true},
		{"services.x.auth", `"-----BEGIN OPENSSH PRIVATE KEY-----hunter2"`, true},
		{"services.x.auth", `"ghp_hunter2hunter2hunter2hunter2hunter2"`, true},
		{"services.x.name", `"hunter2"`, false},
		{"services.x.passwordFile", `"/run/hunter2"`, false},
		{"services.x.passwordFile", `"hunter2"`, true},
		{"services.x.tokenPath", `{"_":"path","p":"/run/hunter2"}`, false},
		{"services.x.keyboard", `"hunter2"`, false},
	} {
		got := value(t, c.value).Render(strings.Split(c.path, "."))
		if hidden := !strings.Contains(got, shown); hidden != c.hidden {
			t.Errorf("%s = %s renders as %s", c.path, c.value, got)
		}
	}
}

func TestRenderIsBounded(t *testing.T) {
	long := value(t, `"`+strings.Repeat("é", 900)+`"`)
	if got := long.Render([]string{"a"}); len(got) > maxRendered+20 || !strings.HasSuffix(got, "...") {
		t.Errorf("%d bytes ending in %q", len(got), got[len(got)-10:])
	}
}
