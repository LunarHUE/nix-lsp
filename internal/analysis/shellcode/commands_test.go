package shellcode

import (
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// scan returns the commands of a script, with a ? after those that a missing program
// would not break. The text may have ${nix} for an interpolation.
func scan(t *testing.T, script string) (names []string, c Commands) {
	t.Helper()
	src := "{ script = ''\n" + script + "\n''; }"
	tree := parse(t, src)
	found := Find(tree)
	if len(found) != 1 {
		t.Fatalf("%d scripts in %q", len(found), src)
	}
	c = found[0].Commands()
	for _, command := range c.List {
		name := command.Name
		if got := found[0].Text[command.Start:command.End]; got != name {
			t.Errorf("%q is at %q", name, got)
		}
		if c.Optional[name] {
			name += "?"
		}
		names = append(names, name)
	}
	return names, c
}

func TestCommands(t *testing.T) {
	for script, want := range map[string]string{
		"jq . a | sort -u && rm b; ls &":          "jq sort rm ls",
		"a=1 b+=2 c[1]=3 jq":                      "jq",
		"a=$(jq . x | wc -l) b=\"$(sed s/a/b/)\"": "jq wc sed",
		"x=`date +%s`":                            "date",
		"if grep -q x y; then ls; elif cat z; then rm q; else mv a b; fi": "grep ls cat rm mv",
		"while read -r x; do stat \"$x\"; done < <(find . -type f)":       "stat find",
		"for f in curl wget; do sed x; done | sort":                       "sed sort",
		"for ((i=0;i<3;i++)); do seq 1; done":                             "seq",
		"for x do ls; done":                                               "ls",
		"case $1 in curl|wget) jq ;; (rm) ls;; *) cat ;& esac":            "jq ls cat",
		"case x in\n # curl here\n a) jq\n esac":                          "jq",
		"{ jq; ls; } 2>&1 >/dev/null":                                     "jq ls",
		"( jq; ls )":                                                      "jq ls",
		"! jq":                                                            "jq",
		"time jq":                                                         "jq",
		"cat <<EOF | sort\ncurl it's\nEOF\nls":                            "cat sort ls",
		"cat <<-'E F'\n\tcurl $(\n\tE F\nls":                              "cat ls",
		"cat <<A <<B\nx\nA\ny\nB\nls":                                     "cat ls",
		"grep x <<< curl":                                                 "grep",
		"[[ $a =~ ^(curl|wget)$ && -n \"$(jq x)\" ]] && ls":               "jq ls",
		"[ -f x ] && ls":                                                  "ls",
		"(( a > 1 )) && ls":                                               "ls",
		"a=(curl wget $(jq .)) ls":                                        "jq ls",
		"a=(\n curl # it's\n wget\n)\nls":                                 "ls",
		"declare -a x=(curl); ls":                                         "ls",
		"echo $((1 + 2)) ''${x:-$(jq)} ''${y//a/\"b c\"}; ls":             "jq ls",
		"echo ''${#x} $# ''${x#\\'}; ls":                                  "ls",
		"echo 'curl; wget' \"rm; ls\" # rm":                               "",
		"echo a\\\n curl\nls":                                             "ls",
		"> file jq":                                                       "jq",
		"2>/dev/null jq 3>&-":                                             "jq",
		"/bin/jq; ./jq; ~/jq; \"jq\"; j\\q; $jq; j$q":                     "",
		"exec curl x":                                                     "curl",
		"exec 3>x; exec -a y curl":                                        "",
		"nohup curl &":                                                    "nohup curl",
		"timeout 5 curl":                                                  "timeout curl",
		"timeout -k 5 9 curl":                                             "timeout",
		"timeout $x curl":                                                 "timeout",
		"env A=b curl":                                                    "env curl",
		"env -i curl":                                                     "env",
		"find | xargs rm":                                                 "find xargs rm",
		"find | xargs -0 -r rm":                                           "find xargs rm",
		"find | xargs -n 1 rm":                                            "find xargs",
		"sudo curl":                                                       "sudo",
		"ssh host curl":                                                   "ssh",
		"ssh host 'curl; wget'":                                           "ssh",
		"nix shell nixpkgs#curl -c curl":                                  "nix",
		"chroot /mnt curl":                                                "chroot",
		"command curl":                                                    "curl",
		"command -v curl; curl":                                           "curl?",
		"type curl wget >/dev/null; curl; wget":                           "curl? wget?",
		"hash curl; curl":                                                 "curl?",
		"which curl; curl":                                                "which curl?",
		"curl x || true":                                                  "curl?",
		"curl x | jq || :; ls":                                            "curl? jq? ls",
		"a && curl || b":                                                  "a? curl? b",
		"{ curl; } || b; ls":                                              "curl? b ls",
		"x=$(curl) || b":                                                  "curl? b",
		"curl; curl || true":                                              "curl? curl?",
	} {
		names, c := scan(t, script)
		if got := strings.Join(names, " "); got != want || !c.Complete {
			t.Errorf("%q has %q, complete %v, want %q", script, got, c.Complete, want)
		}
	}
}

func TestCommandsDefined(t *testing.T) {
	_, c := scan(t, "f() { jq; }\nfunction g { ls; }\nfunction h-1() ( ls )\nf; g")
	for _, name := range []string{"f", "g", "h-1"} {
		if !c.Defined[name] {
			t.Errorf("%s is not defined", name)
		}
	}
	if !c.Complete || c.Defined["jq"] {
		t.Errorf("got %+v", c)
	}
}

// In each of these something that nixls cannot see may define the command.
func TestCommandsIncomplete(t *testing.T) {
	for _, script := range []string{
		"PATH=/x:$PATH\njq", "export PATH=/x\njq", "read PATH\njq", "echo \"$PATH\"\njq",
		". ./lib\njq", "source lib.sh\njq", "eval \"$x\"\njq", "alias jq=x\njq", "builtin source x; jq",
		"enable -n x\njq", "shopt -s expand_aliases\njq", "command . ./x; jq",
		"${nix}\njq", "x; ${nix}; jq", "${nix} jq", "if ${nix}; then jq; fi", "x${nix}y\njq",
		"command_not_found_handle() { :; }\njq",
		"for c in a b; do command -v $c; done; jq",
		"set -k; jq x",
	} {
		if _, c := scan(t, script); c.Complete {
			t.Errorf("%q is complete", script)
		}
	}
	// Here the text is no shell that nixls reads to its end, so it has no commands.
	for _, script := range []string{
		"jq 'x", "jq \"x", "jq $(ls", "jq ''${x", "jq `ls", "if jq; then ls", "jq; fi", "jq )", "jq (x)",
		"case x in a) jq", "{ jq", "cat <<EOF\njq", "[[ x", "(( x", "f() jq", "ls ;; jq", "| jq", "jq &&",
		"x=`echo \\`jq\\``", "jq; done", "ls !(jq)", "$((ls); jq)",
		strings.Repeat("( ", 500) + "jq" + strings.Repeat(")", 500),
		strings.Repeat("$(", 500) + "jq" + strings.Repeat(")", 500),
	} {
		if names, c := scan(t, script); c.Complete || len(names) > 0 {
			t.Errorf("%q has %q, complete %v", script, names, c.Complete)
		}
	}
}

// An interpolation that is only a part of the arguments or a path hides nothing.
func TestCommandsBesideInterpolations(t *testing.T) {
	for script, want := range map[string]string{
		"jq ${nix} | ls":                    "jq ls",
		"${nix}/bin/x\nls":                  "ls",
		"x=${nix}\nls \"${nix}\" '${nix}'":  "ls",
		"cat <<EOF\n${nix}\nEOF\nls":        "cat ls",
		"if [ ${nix} = 1 ]; then ls; fi":    "ls",
		"''${x} ''${y:-a}\nls \\\n  ${nix}": "ls",
	} {
		names, c := scan(t, script)
		if got := strings.Join(names, " "); got != want || !c.Complete {
			t.Errorf("%q has %q, complete %v, want %q", script, got, c.Complete, want)
		}
	}
}

func TestScriptAt(t *testing.T) {
	src := "{ script = ''\n  echo ''${x} é; jq ${a}\n''; }"
	s := Find(parse(t, src))[0]
	c := s.Commands()
	if len(c.List) != 1 {
		t.Fatalf("got %+v", c)
	}
	r, ok := s.Range(c.List[0])
	want := syntax.Range{Start: syntax.Position{Line: 1, Character: 17}, End: syntax.Position{Line: 1, Character: 19}}
	if !ok || r != want {
		t.Errorf("jq is at %v, want %v", r, want)
	}
	tree := parse(t, src)
	for marked, want := range map[string]bool{"jq": true, "echo": true, "a}": false, "script": false} {
		if got := At(tree, tree.PositionAt(strings.Index(src, marked)+1)) != nil; got != want {
			t.Errorf("in a script at %q: %v", marked, got)
		}
	}
}

func TestCommandsTimeIsLinear(t *testing.T) {
	for _, part := range []string{"jq x || y\n", "$(", "(", "`", "\"", "${", "<<A ", "a=(", "case x in ", "[[ ", "((", "$((", "if ", "a && ", "f() { ", "\\\n", "'"} {
		readCommands(strings.Repeat(part, 200_000/len(part)), nil)
	}
}

func FuzzCommands(f *testing.F) {
	for _, seed := range []string{
		"jq . | sort <<EOF\n$(x)\nEOF\n", "case $x in a|b) y;; esac", "f() { [[ a =~ (b) ]]; }", "a=(b c) d `e` $((1+2))",
		"for ((;;)); do x; done", "if a; then b; elif c; then d; fi || e", "x \\\n y", "${x:-$(y \"z\")}", "<(a) >(b) 2>&1 &> c",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script string) {
		c := readCommands(script, nil)
		last := -1
		for _, command := range c.List {
			if command.Start < 0 || script[command.Start:command.End] != command.Name || command.Name == "" {
				t.Fatalf("%+v in %q", command, script)
			}
			last = max(last, command.Start)
		}
		if !slices.IsSortedFunc(c.List, func(a, b Command) int { return a.Start - b.Start }) {
			t.Fatalf("not sorted in %q", script)
		}
	})
}
