package datafile

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// spell writes a value on one line, with `?` for one that has no certain spelling.
func spell(v *Value) string {
	switch v.Kind {
	case Set:
		var parts []string
		for _, k := range v.Keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k.Name, spell(k.Value)))
		}
		return "{" + strings.Join(parts, " ") + "}"
	case List:
		var parts []string
		for _, item := range v.Items {
			parts = append(parts, spell(item))
		}
		return "[" + strings.Join(parts, " ") + "]"
	case String:
		return fmt.Sprintf("%q", v.Text)
	case Unknown:
		return "?"
	}
	return v.Text
}

type parseCase struct{ name, in, want string } // want "" is an error

func checkParse(t *testing.T, format Format, cases []parseCase) {
	t.Helper()
	for _, tc := range cases {
		f, err := Parse(format, []byte(tc.in))
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: %q gives %s, want an error", tc.name, tc.in, spell(f.Root))
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %q: %v", tc.name, tc.in, err)
		} else if got := spell(f.Root); got != tc.want {
			t.Errorf("%s: %q gives %s, want %s", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestJSON(t *testing.T) {
	checkParse(t, JSON, []parseCase{
		{"values", `{"a": 1, "b": [true, false, null, "x"], "c": {}, "d": []}`, `{a=1 b=[true false null "x"] c={} d=[]}`},
		{"top level", ` 12 `, `12`},
		{"byte order mark", "\ufeff{}", `{}`},
		{"escapes", `"\"\\\/\b\f\n\r\t\u00e9\ud83d\ude00"`, `"\"\\/\b\f\n\r\té😀"`},
		{"numbers", `[0, -0, -12, 1.5, 1e3, -2.50, 1E+2, 0.0, -0.0]`, `[0 0 -12 1.5 1000.0 -2.5 100.0 0.0 -0.0]`},
		{"largest", `[9223372036854775807, -9223372036854775808]`, `[9223372036854775807 -9223372036854775808]`},
		{"too large for Nix", `[9223372036854775808, 18446744073709551616, -9223372036854775809]`, `[? ? ?]`},
		{"small float", `1e-400`, `0.0`},
		{"huge float", `1e400`, ``},
		{"empty", ``, ``},
		{"blank", "  \n", ``},
		{"trailing comma", `{"a": 1,}`, ``},
		{"trailing comma in a list", `[1,]`, ``},
		{"trailing content", `{} {}`, ``},
		{"comment", "{} // no", ``},
		{"leading zero", `01`, ``},
		{"plus", `+1`, ``},
		{"no digits after the point", `1.`, ``},
		{"no digits in the exponent", `1e`, ``},
		{"single quotes", `{'a': 1}`, ``},
		{"bare key", `{a: 1}`, ``},
		{"no value", `{"a"}`, ``},
		{"literal", `nul`, ``},
		{"longer literal", `nullx`, ``},
		{"control character", "\"a\tb\"", ``},
		{"unknown escape", `"\x"`, ``},
		{"NUL", `"\u0000"`, ``},
		{"lone high surrogate", `"\ud83d"`, ``},
		{"lone low surrogate", `"\ude00"`, ``},
		{"high surrogate and another escape", `"\ud83d\u0041"`, ``},
		{"invalid UTF-8", "\"\xff\"", ``},
		{"open string", `"a`, ``},
		{"open escape", `"\u12`, ``},
		{"open set", `{"a": 1`, ``},
		{"open list", `[1`, ``},
		{"duplicate", `{"a": 1, "a": 2}`, ``},
		{"duplicate by an escape", `{"a": 1, "\u0061": 2}`, ``},
		{"form feed is no space", "\f{}", ``},
		{"deep", strings.Repeat("[", 100000), ``},
	})
}

func TestTOML(t *testing.T) {
	checkParse(t, TOML, []parseCase{
		{"empty", ``, `{}`},
		{"values", "a = 1\nb = [true, false, \"x\"]\nc = {}\nd = []\n", `{a=1 b=[true false "x"] c={} d=[]}`},
		{"comments", "# one\na = 1 # two\n # three\n[b] # four\n", `{a=1 b={}}`},
		{"CRLF", "a = 1\r\nb = 2\r\n", `{a=1 b=2}`},
		{"byte order mark", "\ufeffa = 1", `{a=1}`},
		{"keys", `a-b_1 = 1
"c d" = 2
'e\f' = 3
4 = 4
"" = 5
x . "y" = 6`, `{a-b_1=1 c d=2 e\f=3 4=4 =5 x={y=6}}`},
		{"tables", "[a]\nx = 1\n[a.b]\ny = 2\n[c.d.e]\nz = 3\n[c]\nw = 4", `{a={x=1 b={y=2}} c={d={e={z=3}} w=4}}`},
		{"arrays of tables", "[[a]]\nx = 1\n[[a]]\nx = 2\n[a.b]\ny = 3\n[[a.c]]\n", `{a=[{x=1} {x=2 b={y=3} c=[{}]}]}`},
		{"inline", `a = { x = 1, y.z = "w", y.v = 2 }`, `{a={x=1 y={z="w" v=2}}}`},
		{"lists over lines", "a = [ # one\n 1, # two\n 2,\n # three\n]", `{a=[1 2]}`},
		{"mixed list", `a = [1, "b", 2.0, {c = 1}]`, `{a=[1 "b" 2.0 {c=1}]}`},
		{"integers", `a = [+99, -17, 0, +0, -0, 1_000, 0xDEAD_beef, 0o755, 0b1101]`, `{a=[99 -17 0 0 0 1000 3735928559 493 13]}`},
		{"floats", `a = [+1.0, -0.01, 5e+22, 1e06, -2E-2, 6.626e-34, 224_617.445_991]`, `{a=[1.0 -0.01 5e+22 1000000.0 -0.02 6.626e-34 224617.445991]}`},
		{"special floats", `a = [inf, -inf, +inf, nan, -nan]`, `{a=[? ? ? ? ?]}`},
		{"strings", `a = "\b\t\n\f\r\"\\\u00E9\U0001F600"
b = 'C:\new'`, `{a="\b\t\n\f\r\"\\é😀" b="C:\\new"}`},
		{"multi-line strings", "a = \"\"\"\nx\ny \\\n   \n  z\"\"\"\nb = '''\nl\\m'''\nc = \"\"\"a \"\"quoted\"\" \"\"\"\"\"", `{a="x\ny z" b="l\\m" c="a \"\"quoted\"\" \"\""}`},
		{"multi-line string with CR", "a = \"\"\"x\r\ny\"\"\"\r\nb = 1", `{a=? b=1}`},
		{"dates", "a = 1979-05-27T07:32:00Z\nb = 1979-05-27 07:32:00.5-07:00 # c\nc = 1979-05-27\nd = 07:32:00\ne = [1979-05-27, 1]", `{a=? b=? c=? d=? e=[? 1]}`},
		{"dotted keys", "a.b = 1\na.c.d = 2\na.c.e = 3", `{a={b=1 c={d=2 e=3}}}`},
		{"table in a dotted one", "[f]\na.b = 1\n[f.a.t]\nx = 1", `{f={a={b=1 t={x=1}}}}`},

		{"no value", "a =", ``},
		{"no key", "= 1", ``},
		{"two on a line", "a = 1 b = 2", ``},
		{"duplicate key", "a = 1\na = 2", ``},
		{"duplicate by quotes", "a = 1\n\"a\" = 2", ``},
		{"duplicate table", "[a]\n[a]", ``},
		{"key and table", "a = 1\n[a]", ``},
		{"key and table path", "a = 1\n[a.b]", ``},
		{"dotted key into a table", "[a.b.c]\nz = 9\n[a]\nb.c.t = 1", ``},
		{"table of a dotted key", "[f]\na.b = 1\n[f.a]", ``},
		{"table in an inline one", "a = {}\n[a.b]", ``},
		{"key in an inline one", "a = {x.y = 1}\na.x.z = 2", ``},
		{"duplicate in an inline one", "a = {x = 1, x = 2}", ``},
		{"more of a list", "a = []\n[[a]]", ``},
		{"table into a list", "a = [{}]\n[a.b]", ``},
		{"array of tables over a table", "[a]\n[[a]]", ``},
		{"table over an array of tables", "[[a]]\n[a]", ``},
		{"newline in an inline table", "a = {\nx = 1}", ``},
		{"trailing comma in an inline table", "a = {x = 1,}", ``},
		{"too large", "a = 9223372036854775808", ``},
		{"leading zero", "a = 01", ``},
		{"signed hex", "a = +0x1", ``},
		{"underscore at the end", "a = 1_", ``},
		{"two underscores", "a = 1__0", ``},
		{"point without digits", "a = 1.", ``},
		{"point first", "a = .5", ``},
		{"leading zero in a float", "a = 03.14", ``},
		{"unknown escape", `a = "\x41"`, ``},
		{"escape of TOML 1.1", `a = "\e"`, ``},
		{"surrogate", `a = "\ud800"`, ``},
		{"NUL", `a = "\u0000"`, ``},
		{"newline in a string", "a = \"x\ny\"", ``},
		{"control character", "a = \"\x01\"", ``},
		{"control character in a comment", "# \x01", ``},
		{"lone CR", "a = 1\rb = 2", ``},
		{"invalid UTF-8", "a = \"\xff\"", ``},
		{"open string", `a = "x`, ``},
		{"open multi-line string", `a = """x""`, ``},
		{"six quotes", `a = """x""""""`, ``},
		{"open list", `a = [1`, ``},
		{"open table", `[a`, ``},
		{"empty table name", `[]`, ``},
		{"space in brackets", "[ [a]]", ``},
		{"word", `a = yes`, ``},
		{"capital literal", `a = True`, ``},
		{"deep", "a = " + strings.Repeat("[", 100000), ``},
		{"deep dotted key", strings.Repeat("a.", 100000) + "a = 1", ``},
	})
}

// A date makes Nix refuse the file, and so does a large number, so nothing certain can be said about it.
func TestComplete(t *testing.T) {
	for _, tc := range []struct {
		format Format
		in     string
		want   bool
	}{
		{JSON, `{"a": 1}`, true},
		{JSON, `{"a": 9223372036854775807}`, true},
		{JSON, `{"a": 9223372036854775808}`, false},
		{TOML, "a = 1", true},
		{TOML, "a = inf", true},
		{TOML, "a = 1979-05-27", false},
		{TOML, "[b]\na = [07:32:00]", false},
	} {
		f, err := Parse(tc.format, []byte(tc.in))
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
		} else if f.Complete != tc.want {
			t.Errorf("%q: complete = %v", tc.in, f.Complete)
		}
	}
}

func TestFind(t *testing.T) {
	for _, tc := range []struct {
		format     Format
		in, path   string
		line, char int
		length     int
	}{
		{JSON, "{\n  \"a\": {\"é😀\": 1, \"b\": 2}\n}", "a.b", 1, 19, 1},
		{JSON, "{\n  \"a\": {\"é😀\": 1, \"b\": 2}\n}", "a.é😀", 1, 9, 3},
		{JSON, "\ufeff{\"a\": 1}", "a", 0, 2, 1},
		{JSON, `{"\u0061": 1}`, "a", 0, 2, 6},
		{TOML, "[a.b]\nc = 1", "a", 0, 1, 1},
		{TOML, "[a.b]\nc = 1", "a.b", 0, 3, 1},
		{TOML, "[a.b]\nc = 1", "a.b.c", 1, 0, 1},
		{TOML, "[a.b]\nc = 1\n[a]", "a", 2, 1, 1},
		{TOML, "x.\"y z\" = 1", "x.y z", 0, 3, 3},
		{TOML, "[[p]]\n[[p]]", "p", 0, 2, 1},
		{TOML, "a = { bc = 1 }", "a.bc", 0, 6, 2},
	} {
		f, err := Parse(tc.format, []byte(tc.in))
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		found := f.Find(strings.Split(tc.path, "."))
		if found.Key == nil || len(found.Missing) > 0 {
			t.Errorf("%q: no %s", tc.in, tc.path)
			continue
		}
		got := f.Range(found.Key)
		if got.Start.Line != tc.line || got.Start.Character != tc.char || got.End.Line != tc.line || got.End.Character != tc.char+tc.length {
			t.Errorf("%q: %s is at %+v, want %d:%d and %d long", tc.in, tc.path, got, tc.line, tc.char, tc.length)
		}
	}
}

func TestFindMissing(t *testing.T) {
	f, err := Parse(JSON, []byte(`{"a": {"b": 1}, "l": []}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, in, missing string }{
		{"a.b", "1", ""},
		{"a.c", "{b=1}", "c"},
		{"x.y", `{a={b=1} l=[]}`, "x.y"},
		{"a.b.c", "1", "c"},
		{"l.0", "[]", "0"},
	} {
		found := f.Find(strings.Split(tc.path, "."))
		if got := strings.Join(found.Missing, "."); got != tc.missing || spell(found.Value) != tc.in {
			t.Errorf("%s: %q is missing in %s, want %q in %s", tc.path, got, spell(found.Value), tc.missing, tc.in)
		}
	}
}

func TestShow(t *testing.T) {
	for _, tc := range []struct{ in, short, long string }{
		{`"x"`, `"x"`, `"x"`},
		{`"a\"${b}\n"`, `"a\"\${b}\n"`, `"a\"\${b}\n"`},
		{`"` + strings.Repeat("é", 300) + `"`, `"` + strings.Repeat("é", shortText) + `…"`, `"` + strings.Repeat("é", longText) + `…"`},
		{`12`, `12`, `12`},
		{`null`, `null`, `null`},
		{`{}`, `{ }`, `{ }`},
		{`[]`, `[ ]`, `[ ]`},
		{`{"a": 1}`, `{ a }`, "{\n  a = 1;\n}"},
		{`{"a": {"b": 1}, "c d": [1, 2]}`, `{ a, "c d" }`, "{\n  a = { b };\n  \"c d\" = [ 2 items ];\n}"},
		{`[1]`, `[ 1 item ]`, `[ 1 item ]`},
		{`{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1}`, `{ a, b, c, d, … 6 names }`, "{\n  a = 1;\n  b = 1;\n  c = 1;\n  d = 1;\n  e = 1;\n  f = 1;\n}"},
		{`{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1,"g":1,"h":1,"i":1,"j":1,"k":1}`, `{ a, b, c, d, … 11 names }`,
			"{\n  a = 1;\n  b = 1;\n  c = 1;\n  d = 1;\n  e = 1;\n  f = 1;\n  g = 1;\n  h = 1;\n  i = 1;\n  j = 1;\n  # 1 more\n}"},
		{`{"a": 18446744073709551616}`, `{ a }`, "{\n  a = …;\n}"},
		{`18446744073709551616`, ``, ``},
	} {
		f, err := Parse(JSON, []byte(tc.in))
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if got := f.Root.Short(); got != tc.short {
			t.Errorf("%s: short is %s, want %s", tc.in, got, tc.short)
		}
		if got := f.Root.Long(); got != tc.long {
			t.Errorf("%s: long is %s, want %s", tc.in, got, tc.long)
		}
	}
}

func TestSecretName(t *testing.T) {
	for _, name := range []string{".env.json", ".env", "prod.env.toml", "secrets.json", "app-Secret.toml", "secrets/db.json", "nix/credentials/x.json",
		"api-token.json", "tokens.toml", "x.sops.json", ".sops/x.json", "key.age", "age/keys.json", "passwords.json", "passwd.json", "db.enc.json",
		"private-key.json", "private_key.toml", "privatekey.json", "auth.json", "id_rsa.json"} {
		if !SecretName(name) {
			t.Errorf("%s is not taken for a secret", name)
		}
	}
	for _, name := range []string{"package.json", "Cargo.toml", "nix/pins.json", "images.lock", "environment.json", "packages.json", "author.json",
		"storage/x.json", "pages.json", "encoding.json", "public-keys.json"} {
		if SecretName(name) {
			t.Errorf("%s is taken for a secret", name)
		}
	}
}

func TestSecretContent(t *testing.T) {
	for in, want := range map[string]bool{
		`{"a": "ENC[..]", "sops": {"version": "3"}}`: true,
		`{"a": {"sops": {}}}`:                        false,
		`[]`:                                         false,
	} {
		f, err := Parse(JSON, []byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if f.Secret != want {
			t.Errorf("%s: secret = %v", in, f.Secret)
		}
	}
}

// TestSize compares with the memory in use. A file of small values takes many times its
// length.
func TestSize(t *testing.T) {
	var sets, tables strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&sets, `"key%d":{"a":1,"b":[1,2]},`, i)
		fmt.Fprintf(&tables, "[key%d]\na = 1\n", i)
	}
	for name, test := range map[string]struct {
		format Format
		text   string
	}{
		"sets":   {JSON, "{" + sets.String() + `"z":1}`},
		"lists":  {JSON, "[" + strings.Repeat("[],", 100000) + "[]]"},
		"text":   {JSON, `"` + strings.Repeat("x", 1<<20) + `"`},
		"tables": {TOML, tables.String()},
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		f, err := Parse(test.format, []byte(test.text))
		if err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		used := float64(after.HeapAlloc) - float64(before.HeapAlloc)
		if ratio := float64(f.Size) / used; ratio < 0.75 || ratio > 1.5 {
			t.Errorf("%s: Size is %d and %.0f bytes are in use", name, f.Size, used)
		}
		runtime.KeepAlive(f)
		runtime.KeepAlive(test.text)
	}
}
