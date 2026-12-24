package shellcode

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

func parse(t *testing.T, src string) *syntax.Tree {
	t.Helper()
	tree, err := syntax.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if tree.Root().HasError() {
		t.Fatalf("syntax error in %s", src)
	}
	return tree
}

func texts(scripts []*Script) []string {
	out := []string{}
	for _, s := range scripts {
		out = append(out, strings.TrimSpace(s.Text))
	}
	return out
}

func TestFind(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"phase", `{ buildPhase = ''one''; }`, "one"},
		{"hook", `{ a.shellHook = ''one''; }`, "one"},
		{"service", `{ systemd.services.${x}.script = ''one''; }`, "one"},
		{"quoted name", `{ services."a".preStart = ''one''; }`, "one"},
		{"let", `let installPhase = ''one''; in 1`, "one"},
		{"longer name", `{ myscript = ''one''; scripts = ''two''; }`, ""},
		{"other string", `{ script = "one"; }`, ""},
		{"writeShellScript", `writeShellScript "x" ''one''`, "one"},
		{"writeShellScriptBin", `pkgs.writeShellScriptBin name ''one''`, "one"},
		{"writeText", `writeText "x" ''one''`, ""},
		{"runCommand", `pkgs.runCommand "x" { d = ''no''; } ''one''`, "one"},
		{"runCommand variants", `[ (runCommandLocal n e ''one'') (runCommandCC n e ''two'') (runCommandNoCC n e ''three'') ]`, "one two three"},
		{"a call of a call", `(f x).runCommand "x" { } ''one''`, "one"},
		{"another function first", `(a.b or runCommand) "x" { } ''one''`, ""},
		{"runCommand without its script", `runCommand "x" ''one''`, ""},
		{"writeShellApplication", `writeShellApplication { name = "x"; text = ''one''; }`, "one"},
		{"writeShellApplication rec", `pkgs.writeShellApplication rec { text = ''one''; }`, "one"},
		{"other text", `{ a.text = ''one''; b = f { text = ''two''; }; }`, ""},
		{"deeper text", `writeShellApplication { passthru.text = ''one''; meta = { text = ''two''; }; }`, ""},
		{"concatenated", `{ script = ''one'' + x; b = runCommand "x" { } (''two'' + y); }`, ""},
		{"only an interpolation", "{ script = ''\n  ${x}\n''; }", ""},
		{"empty", `{ script = ''''; }`, ""},
		{"nested", `{ script = ''one ${writeShellScript "x" ''two''}''; }`, "one nix_value two"},
		{"another shell", `{ programs.fish.shellInit = ''one''; programs.zsh = { initExtra = ''two''; }; }`, ""},
		{"another language", "{ script = ''\n  #!/usr/bin/env python3\n  one\n''; }", ""},
		{"a Python test", "{ script = ''\n  start_all()\n  machine.succeed(\"one\")\n''; }", ""},
		{"a Python block", "{ script = ''\n  with subtest(\"one\"):\n    pass\n''; }", ""},
		{"a function with a dot", "{ script = ''\n  my.one() {\n    two\n  }\n''; }", "my.one() {\n  two\n}"},
		{"a shebang for bash", "writeShellScript \"x\" ''\n  #!${pkgs.bash}/bin/bash\n  one\n''", "#!nix_value/bin/bash\none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(texts(Find(parse(t, tc.src))), " "); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBrokenTreeHasNoScripts(t *testing.T) {
	tree, err := syntax.Parse([]byte("{ script = ''one''; a = ; }"))
	if err != nil {
		t.Fatal(err)
	}
	if got := Find(tree); len(got) != 0 {
		t.Errorf("got %q", texts(got))
	}
}

// TestText compares with what nix-instantiate --eval prints for the same strings.
func TestText(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"indentation", "''\n    a\n      b\n\n    c\n  ''", "a\n  b\n\nc\n"},
		{"first line", "''a\n    b\n  c''", "a\n    b\n  c"},
		{"one line", "''  a''", "a"},
		{"spaces after the opening", "''   \n  a''", "a"},
		{"blank line with spaces", "''\n    a\n \n    b\n''", "a\n\nb\n"},
		{"tabs are text", "''\n\ta\n  b\n''", "\ta\n  b\n"},
		{"interpolation ends the indentation", "''\n    a\n  ${b}\n''", "  a\nnix_value\n"},
		{"escape ends the indentation", "''\n    a\n  ''$b\n''", "  a\n$b\n"},
		{"escapes", `''a ''$b ''${c} ''' ''\n ''\t ''\x $$d''`, "a $b ${c} '' \n \t x $$d"},
		{"interpolation over lines", "''\n  a ${f {\n    b = 1;\n  }} c\n  d\n''", "a nix_value c\nd\n"},
		{"line ends of Windows", "''\r\n  a\r\n    b\r\n  ''", "a\n  b\n"},
		{"wide text", "''\n  é 😀 ${b} é\n''", "é 😀 nix_value é\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scripts := Find(parse(t, "writeShellScript n "+tc.src))
			if len(scripts) != 1 || scripts[0].Text != tc.want {
				t.Errorf("got %q, want %q", texts(scripts), tc.want)
			}
		})
	}
}

// problem returns a finding of ShellCheck on the first occurrence of from in the
// script, up to the end of to.
func problem(t *testing.T, s *Script, code int, from, to string) Problem {
	t.Helper()
	i := strings.Index(s.Text, from)
	if i < 0 {
		t.Fatalf("no %q in %q", from, s.Text)
	}
	j := i + strings.Index(s.Text[i:], to) + len(to)
	at := func(offset int) (line, column int) {
		before := s.Text[:offset]
		return strings.Count(before, "\n") + 1, len([]rune(before[strings.LastIndexByte(before, '\n')+1:])) + 1
	}
	p := Problem{Code: code, Level: "warning", Message: "why"}
	p.Line, p.Column = at(i)
	p.EndLine, p.EndColumn = at(j)
	return p
}

func published(tree *syntax.Tree, s *Script, problems ...Problem) []diag.Published {
	return diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, s.Findings(problems))
}

func TestRanges(t *testing.T) {
	const src = "{\n  \"é\" = 1;\n  script = ''\n    one two\n      é 😀 bad ''$out ''' end\n    ${x} near ${y}\n    three\n  '';\n}"
	for _, tc := range []struct{ name, from, to, want string }{
		{"a word", "two", "two", "two"},
		{"after wide text", "bad", "bad", "bad"},
		{"over lines", "two", "é", "two\n      é"},
		{"an escape", "$out", "$out", "''$out"},
		{"two characters from an escape", "''", "''", "'''"},
		{"after escapes", "end", "end", "end"},
		{"between placeholders", "near", "near", "near"},
		{"a placeholder", "nix_value", "nix_value", ""},
		{"over a placeholder", "end", "three", ""},
		{"next to a placeholder", "nix_value", "nix_value near", ""},
		{"no width", "three", "", "t"},
		{"no width after a placeholder", "\nthree", "", ""},
		{"no width at the end of a line", "\n  é", "", "o"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, src)
			scripts := Find(tree)
			if len(scripts) != 1 {
				t.Fatalf("%d scripts", len(scripts))
			}
			got := ""
			for _, d := range published(tree, scripts[0], problem(t, scripts[0], 2046, tc.from, tc.to)) {
				got += src[tree.OffsetAt(d.Range.Start):tree.OffsetAt(d.Range.End)]
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPositionsOutsideTheScript(t *testing.T) {
	tree := parse(t, "{ script = ''one''; }")
	for _, p := range []Problem{{Line: 9, EndLine: 9, Column: 1, EndColumn: 1}, {}, {Line: 1, Column: 99, EndLine: 1, EndColumn: 2}} {
		p.Code, p.Level = 2046, "warning"
		published(tree, Find(tree)[0], p) // must not panic
	}
}

func TestFilter(t *testing.T) {
	const phase, service = "{ buildPhase = ''one''; }", "{ script = ''one''; }"
	const script, app = `writeShellScript "x" ''one''`, "writeShellApplication { text = ''one''; excludeShellChecks = [ \"SC2046\" ]; }"
	for _, tc := range []struct {
		name, src string
		code      int
		level     string
		want      string
	}{
		{"warning", phase, 2069, "warning", "SC2069"},
		{"error", phase, 2068, "error", "SC2068"},
		{"info", phase, 2086, "info", ""},
		{"style", phase, 2006, "style", ""},
		{"the build sets variables", script, 2154, "warning", ""},
		{"cd in a phase", phase, 2164, "warning", ""},
		{"cd in a service", service, 2164, "warning", ""},
		{"cd in a script", script, 2164, "warning", "SC2164"},
		{"unused in a phase", phase, 2034, "warning", ""},
		{"unused in a script", script, 2034, "warning", "SC2034"},
		{"unused next to an interpolation", `writeShellScript "x" ''one two ${y}''`, 2034, "warning", ""},
		{"splitting in a phase", phase, 2046, "warning", ""},
		{"splitting in a script", script, 2046, "warning", "SC2046"},
		{"export with a command in a phase", phase, 2155, "warning", ""},
		{"export with a command in a service", service, 2155, "warning", "SC2155"},
		{"local in a phase", phase, 2168, "error", ""},
		{"local in a script", script, 2168, "error", "SC2168"},
		{"the word done", script, 1010, "warning", ""},
		{"an empty variable for one command", script, 1007, "warning", ""},
		{"a second #! line", script, 1128, "error", ""},
		{"a constant condition", script, 2050, "warning", "SC2050"},
		{"a condition with an interpolation", "writeShellScript \"x\" ''[ ${y} one ]''", 2050, "warning", ""},
		{"a condition on another line", "writeShellScript \"x\" ''\n${y}\none''", 2050, "warning", "SC2050"},
		{"excluded", app, 2046, "warning", ""},
		{"not excluded", app, 2068, "warning", "SC2068"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := parse(t, tc.src)
			s := Find(tree)[0]
			p := problem(t, s, tc.code, "one", "one")
			p.Level = tc.level
			got := ""
			for _, d := range published(tree, s, p) {
				got += d.Code
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSeverityAndMessage(t *testing.T) {
	tree := parse(t, "{ script = ''one''; }")
	s := Find(tree)[0]
	p := problem(t, s, 2068, "one", "one")
	p.Level = "error"
	if d := published(tree, s, p)[0]; d.Severity != syntax.SeverityError || d.Message != "why" {
		t.Errorf("got %+v", d)
	}
	p.Level = "warning"
	if d := published(tree, s, p)[0]; d.Severity != syntax.SeverityWarning {
		t.Errorf("got %+v", d)
	}
}

// TestLines: an ignore comment can stand above the binding or call, or above the
// line on which the string opens.
func TestLines(t *testing.T) {
	tree := parse(t, "{\n  a = runCommand \"x\" {\n  } ''\n    one\n  '';\n  script = ''\n    two\n  '';\n}")
	scripts := Find(tree)
	if len(scripts) != 2 || !slices.Equal(scripts[0].Lines(), []int{1, 2}) || !slices.Equal(scripts[1].Lines(), []int{5, 5}) {
		t.Fatalf("got %q", texts(scripts))
	}
}

func TestParse(t *testing.T) {
	const out = `{"comments":[{"file":"-","line":1,"endLine":2,"column":3,"endColumn":4,"level":"warning","code":2046,"message":"Quote this.","fix":null}]}`
	want := Problem{Line: 1, EndLine: 2, Column: 3, EndColumn: 4, Level: "warning", Code: 2046, Message: "Quote this."}
	if got, err := Parse(out); err != nil || len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := Parse("no JSON"); err == nil {
		t.Error("no error")
	}
}

func TestIsCode(t *testing.T) {
	for code, want := range map[string]bool{"SC2046": true, "SC1000": true, "SC204": false, "SC20466": false, "sc2046": false, "SC3x46": false, "": false} {
		if IsCode(code) != want {
			t.Errorf("IsCode(%q) = %v", code, !want)
		}
	}
	if got := Link("SC2046"); got != "https://www.shellcheck.net/wiki/SC2046" {
		t.Error(got)
	}
}

// TestNamesMatchTheGrammar keeps the strings that are checked and the ones that VS
// Code colors the same.
func TestNamesMatchTheGrammar(t *testing.T) {
	const file = "../../../editors/vscode/syntaxes/nix-embedded-shell.tmLanguage.json"
	content, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("the Nix build of the server leaves out the extension")
	}
	if err != nil {
		t.Fatal(err)
	}
	var grammar struct {
		Repository map[string]struct{ Begin string }
	}
	if err := json.Unmarshal(content, &grammar); err != nil {
		t.Fatal(err)
	}
	group := regexp.MustCompile(`\((?:\?:)?(\w+(?:\|\w+)+)\)`)
	names := func(rule string) []string {
		m := group.FindStringSubmatch(grammar.Repository[rule].Begin)
		if m == nil {
			t.Fatalf("no list of names in %s", rule)
		}
		return slices.Sorted(slices.Values(strings.Split(m[1], "|")))
	}
	if got, want := slices.Sorted(maps.Keys(attributes)), names("attr-shell"); !slices.Equal(got, want) {
		t.Errorf("attributes: got %q, the grammar has %q", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(calls)), names("call-shell"); !slices.Equal(got, want) {
		t.Errorf("calls: got %q, the grammar has %q", got, want)
	}
	if !strings.Contains(grammar.Repository["call-app"].Begin, application) {
		t.Errorf("the grammar has no rule for %s", application)
	}
}
