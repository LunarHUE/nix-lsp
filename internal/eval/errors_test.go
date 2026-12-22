package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const store = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-source"

var testFiles = files{root: "/work", store: store}

func TestParseError(t *testing.T) {
	for _, c := range []struct {
		name, text, message, file string
		line, column              int
		option                    string
	}{
		{
			name: "innermost position in the workspace",
			text: "error:\n       … while evaluating the attribute 'drvPath'\n         at «github:NixOS/nixpkgs/abc»/lib/modules.nix:408:9:\n          407|\n" +
				"       … while evaluating x\n         at " + store + "/host.nix:3:4:\n            2| a\n" +
				"       … while evaluating y\n         at " + store + "/sub/b.nix:7:2:\n" +
				"       … in nixpkgs\n         at /nix/store/9999456789abcdfghijklmnpqrsvwxyz-source/lib/x.nix:1:1:\n" +
				"\n       error: undefined variable 'foo'\n       at /nix/store/9999456789abcdfghijklmnpqrsvwxyz-source/lib/y.nix:9:9:\n",
			message: "undefined variable 'foo'", file: "/work/sub/b.nix", line: 7, column: 2,
		},
		{
			name:    "syntax error at a real path",
			text:    "error: syntax error, unexpected ';'\n       at /work/flake.nix:1:47:\n            1| {\n",
			message: "syntax error, unexpected ';'", file: "/work/flake.nix", line: 1, column: 47,
		},
		{
			name:    "clean git tree",
			text:    "error: boom\n       at «git+file:///work?rev=abc»/a.nix:2:3:\n",
			message: "boom", file: "/work/a.nix", line: 2, column: 3,
		},
		{
			name: "option that does not exist",
			text: "error:\n       … while calling the 'head' builtin\n         at «github:x»/lib/attrsets.nix:1:1:\n\n" +
				"       error: The option `services.foo.\"a b\"' does not exist. Definition values:\n       - In `" + store + "/host.nix': true\n",
			message: "The option `services.foo.\"a b\"' does not exist", file: "/work/host.nix", option: "services.foo.a b",
		},
		{
			name:    "wrong type",
			text:    "error: A definition for option `networking.hostName' is not of type `string'. Definition values:\n       - In `" + store + "/host.nix': 5\n",
			message: "A definition for option `networking.hostName' is not of type `string'", file: "/work/host.nix", option: "networking.hostName",
		},
		{
			name:    "failed assertions",
			text:    "error:\n       … while x\n\n       error:\n       Failed assertions:\n       - You must set a.\n       - And b.\n",
			message: "Failed assertions: You must set a. And b.",
		},
		{
			name:    "assertion about a definition",
			text:    "error:\n       Failed assertions:\n       - The option definition `services.x.y' in `" + store + "/host.nix' no longer has any effect.\n",
			message: "Failed assertions: The option definition `services.x.y' in `host.nix' no longer has any effect.", file: "/work/host.nix", option: "services.x.y",
		},
		{
			name:    "assertion that names an option",
			text:    "error:\n       Failed assertions:\n       - See foo.nix. You must set boot.loader.grub.devices or services.\n",
			message: "Failed assertions: See foo.nix. You must set boot.loader.grub.devices or services.", option: "boot.loader.grub.devices",
		},
		{name: "nothing known", text: "the nix process ended", message: "the nix process ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := parseError(c.text, testFiles)
			if got.Message != c.message {
				t.Errorf("message %q, want %q", got.Message, c.message)
			}
			if got.File != c.file || got.Line != c.line || got.Column != c.column {
				t.Errorf("at %s:%d:%d, want %s:%d:%d", got.File, got.Line, got.Column, c.file, c.line, c.column)
			}
			if o := strings.Join(got.Option, "."); o != c.option {
				t.Errorf("option %q, want %q", o, c.option)
			}
			if !strings.Contains(got.Trace, strings.TrimSpace(strings.Split(c.text, "\n")[0])) {
				t.Errorf("the trace is cut: %q", got.Trace)
			}
		})
	}
}

func TestErrorsHideSecrets(t *testing.T) {
	for _, text := range []string{
		"error: A definition for option `services.x.password' is not of type `path'. Definition values:\n       - In `" + store + "/host.nix': \"hunter2\"\n",
		"error: The option `services.x.token' has conflicting definition values:\n       - In `" + store + "/host.nix':\n           ''\n             hunter2\n           ''\n",
		"error: The option `x.settings' has conflicting definition values:\n       - In `a': { password = \"hunter2\"; }\n",
	} {
		got := parseError(text, testFiles)
		if strings.Contains(got.Message+got.Trace, "hunter2") {
			t.Errorf("shows a secret: %q %q", got.Message, got.Trace)
		}
	}
}

func TestWorkspacePaths(t *testing.T) {
	for in, want := range map[string]string{
		store + "/a/b.nix":         "/work/a/b.nix",
		"/work/a.nix":              "/work/a.nix",
		"/work2/a.nix":             "",
		store + "/../../etc/x.nix": "",
		"/nix/store/9999456789abcdfghijklmnpqrsvwxyz-source/a.nix": "",
		"«git+file:///work»/a.nix":                                 "/work/a.nix",
		"«git+file:///work/sub?rev=1»/a.nix":                       "",
		"<unknown-file>":                                           "",
	} {
		if got := testFiles.local(in); got != want {
			t.Errorf("local(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseOptionName(t *testing.T) {
	for in, want := range map[string]string{
		"a.b": "a|b", `a."b.c".d`: "a|b.c|d", `a."x\"y"`: `a|x"y`, "a": "a",
		"systemd.services.<name>.x": "systemd|services|<name>|x",
	} {
		if got := strings.Join(parseOptionName(in), "|"); got != want {
			t.Errorf("%s gives %s, want %s", in, got, want)
		}
	}
}

func TestLocate(t *testing.T) {
	src := `{ pkgs, ... }: {
  services.openssh = {
    enable = true;
    settings.PermitRootLogin = "no";
  };
  config.networking.hostName = "x";
  programs.git.enable = true;
  services."a b".c = 1;
}`
	for _, c := range []struct {
		path string
		line int
	}{
		{"services|openssh|enable", 2},
		{"services|openssh|settings|PermitRootLogin", 3},
		{"services|openssh|settings|Other", 1},
		{"networking|hostName", 5},
		{"home-manager|users|me|programs|git|enable", 6},
		{"services|a b|c", 7},
		{"boot|x", -1},
	} {
		r, score := Locate([]byte(src), strings.Split(c.path, "|"))
		line := -1
		if score > 0 {
			line = r.Start.Line
		}
		if line != c.line {
			t.Errorf("%s is on line %d, want %d", c.path, line, c.line)
		}
	}
}

func TestTraceLeavesOutOwnFrames(t *testing.T) {
	got := parseError("error:\n       … while calling the 'toJSON' builtin\n         at «string»:1:39:\n            1| secret-of-ours\n             |   ^\n\n"+
		"       … while evaluating x\n         at "+store+"/host.nix:3:4:\n            2| a\n\n       error: boom\n", testFiles).Trace
	if strings.Contains(got, "ours") || strings.Contains(got, "«string»") || strings.Contains(got, "toJSON") || !strings.Contains(got, "2| a") {
		t.Errorf("got %s", got)
	}
}

func TestParseErrorHidesSecretMessage(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 36)
	got := parseError("error: cannot fetch https://x with "+token, testFiles)
	if strings.Contains(got.Message, token) || strings.Contains(got.Trace, token) {
		t.Errorf("the token is shown: %q, %q", got.Message, got.Trace)
	}
}

// Nix names a module after what imports has, which can be its directory.
func TestLocalNamesTheFileOfADirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"k3s/default.nix", "data/a.nix"} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := files{root: root, store: store}
	for in, want := range map[string]string{"k3s": "k3s/default.nix", "k3s/default.nix": "k3s/default.nix", "data": "data", "data/a.nix": "data/a.nix"} {
		if got := f.local(store + "/" + in); got != filepath.Join(root, filepath.FromSlash(want)) {
			t.Errorf("local(%q) = %q, want %q below the root", in, got, want)
		}
	}
	if got := f.short(store + "/k3s"); filepath.ToSlash(got) != "./k3s/default.nix" {
		t.Errorf("short name %q", got)
	}
}
