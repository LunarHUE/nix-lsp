package server

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// listed is a folder of checks whose default.nix loads the files beside it.
func listed(rest string) string {
	return `{ self, pkgs, lib, ... }:
let
  docs = "the manual";
  web = 1;
  other = { packages = { }; };
  ctx = {
    inherit self pkgs lib;
    packages = { inherit docs web; };
    nodes = { ref = self.nixosConfigurations; };
  };
  local = builtins.readDir ./.;
` + rest
}

// likeAbstract filters as the repository does that asked for this.
const likeAbstract = `  load = source: path: let result = import path ctx; in if result ? checks then { inherit source; } else { checks = result; };
  localFiles = lib.filter
    (name: local.${name} == "regular" && lib.hasSuffix ".nix" name
      && !(lib.elem name [ "default.nix" "special.nix" ]))
    (lib.attrNames local);
in map (name: load "checks/${name}" (./. + "/${name}")) localFiles
`

const check = `{ pkgs, lib, packages, nodes, ... }: { a = packages.docs; b = nodes.ref.x; }`

// docsIs is what the hover on packages.docs has when the server knows the loader.
const docsIs = "the manual"

func TestListedFiles(t *testing.T) {
	names := func(names string) string { return "in map (name: import (./. + \"/${name}\") ctx) (" + names + ")\n" }
	for _, tc := range []struct {
		name, loader string
		more         map[string]string
		known        bool
	}{
		{name: "through a function with a filter", loader: likeAbstract, known: true},
		{name: "all names", loader: names("builtins.attrNames local"), known: true},
		{name: "a suffix alone", loader: names(`lib.filter (lib.hasSuffix ".nix") (lib.attrNames local)`), known: true},
		{name: "a suffix that it lacks", loader: names(`lib.filter (lib.hasSuffix "-checks.nix") (lib.attrNames local)`)},
		{name: "a prefix", loader: names(`lib.filter (n: lib.hasPrefix "we" n) (lib.attrNames local)`), known: true},
		{name: "another name", loader: names(`lib.filter (n: n != "default.nix") (lib.attrNames local)`), known: true},
		{name: "left out", loader: names(`lib.filter (n: n != "web.nix") (lib.attrNames local)`)},
		{name: "or", loader: names(`lib.filter (n: n == "x.nix" || lib.hasSuffix "b.nix" n) (lib.attrNames local)`), known: true},
		{name: "folders only", loader: names(`lib.attrNames (lib.filterAttrs (_: t: t == "directory") local)`)},
		{name: "files only", loader: names(`lib.attrNames (lib.filterAttrs (_: t: t == "regular") local)`), known: true},
		{name: "a filter that is not clear", loader: names(`lib.filter (n: self.wants n) (lib.attrNames local)`)},
		{name: "partly not clear", loader: names(`lib.filter (n: lib.hasSuffix ".nix" n && self.wants n) (lib.attrNames local)`)},
		{name: "not clear but certain", loader: names(`lib.filter (n: lib.hasSuffix ".nix" n || self.wants n) (lib.attrNames local)`), known: true},
		{name: "removed", loader: names(`lib.attrNames (removeAttrs local [ "web.nix" ])`)},
		{name: "another removed", loader: names(`lib.attrNames (removeAttrs local [ "x.nix" ])`), known: true},
		{name: "a name without its ending", loader: "in map (n: import ./${n}.nix ctx) (map (lib.removeSuffix \".nix\") (lib.attrNames local))\n", known: true},
		{name: "an interpolated path", loader: "in map (n: import ./${n} ctx) (lib.attrNames local)\n", known: true},
		{name: "a name for the folder", loader: "  dir = ./.;\nin map (n: import (dir + \"/${n}\") ctx) (lib.attrNames (builtins.readDir dir))\n", known: true},
		{name: "a string", loader: "  dir = ./.;\nin map (n: import \"${dir}/${n}\" ctx) (lib.attrNames (builtins.readDir dir))\n", known: true},
		{name: "a folder and a slash", loader: "in map (n: import (./. + \"/\" + n) ctx) (lib.attrNames local)\n", known: true},
		{name: "a function for a folder", loader: "  all = dir: args: map (n: import (dir + \"/${n}\") args) (lib.attrNames (builtins.readDir dir));\nin all ./. ctx\n", known: true},
		{name: "forEach", loader: "in lib.forEach (lib.attrNames local) (n: import (./. + \"/${n}\") ctx)\n", known: true},
		{name: "concatMap", loader: "in lib.concatMap (n: import (./. + \"/${n}\") ctx) (lib.attrNames local)\n", known: true},
		{name: "genAttrs", loader: "in lib.genAttrs (lib.attrNames local) (n: import (./. + \"/${n}\") ctx)\n", known: true},
		{name: "mapAttrs", loader: "in lib.mapAttrs (n: _: import (./. + \"/${n}\") ctx) local\n", known: true},
		{name: "mapAttrs'", loader: "in lib.mapAttrs' (n: _: lib.nameValuePair n (import (./. + \"/${n}\") ctx)) local\n", known: true},
		{name: "listToAttrs", loader: "in lib.listToAttrs (map (n: { name = n; value = import (./. + \"/${n}\") ctx; }) (lib.attrNames local))\n", known: true},
		{name: "foldl'", loader: "in lib.foldl' (acc: n: acc // import (./. + \"/${n}\") ctx) { } (lib.attrNames local)\n", known: true},
		{name: "a list of paths", loader: "in map (p: import p ctx) (map (n: ./. + \"/${n}\") (lib.attrNames local))\n", known: true},
		{name: "a function of the name", loader: "  load = n: import (./. + \"/${n}\") ctx;\nin map load (lib.attrNames local)\n", known: true},
		{name: "a function called by name", loader: "  load = n: import (./. + \"/${n}\") ctx;\nin [ (load \"web.nix\") ]\n", known: true},
		{name: "the function gets a name from outside", loader: "  load = n: import (./. + \"/${n}\") ctx;\nin [ (load \"web.nix\") (load self.name) ]\n"},
		{name: "a condition", loader: "in lib.mapAttrs (n: t: if t == \"regular\" then import (./. + \"/${n}\") ctx else null) local\n", known: true},
		{name: "a condition that is false", loader: "in lib.mapAttrs (n: t: if t == \"directory\" then import (./. + \"/${n}\") ctx else null) local\n"},
		{name: "a condition that is not clear", loader: "in lib.mapAttrs (n: t: if self.wants n then import (./. + \"/${n}\") ctx else null) local\n"},
		{name: "a condition on something else", loader: "in if self.enable then map (n: import (./. + \"/${n}\") ctx) (lib.attrNames local) else [ ]\n", known: true},
		{name: "modules", loader: "in { imports = map (n: ./. + \"/${n}\") (lib.attrNames local); }\n"},
		{name: "a function from outside", loader: "in map (n: self.load (./. + \"/${n}\") ctx) (lib.attrNames local)\n"},
		{name: "the folder goes elsewhere", loader: "in [ (self.load ./.) ] ++ map (n: import (./. + \"/${n}\") ctx) (lib.attrNames local)\n"},
		{name: "names from elsewhere", loader: "in map (n: import (./. + \"/${n}\") ctx) self.names\n"},
		{name: "a function that calls itself", loader: "  f = n: [ (import (./. + \"/${n}\") ctx) (f n) ];\nin map f (lib.attrNames local)\n"},
		{name: "a list of itself", loader: "  names = map (n: n) names;\nin map (n: import (./. + \"/${n}\") ctx) names\n"},
		{name: "twice", loader: names("lib.attrNames local ++ [ \"web.nix\" ]"), known: true},
		{name: "a walk of the tree", loader: "in map (p: import p ctx) (lib.filesystem.listFilesRecursive ./.)\n"},
		{name: "another caller agrees", loader: likeAbstract, known: true, more: map[string]string{
			"flake/b.nix": "{ load }: { }"}},
		{name: "another caller differs", loader: likeAbstract, more: map[string]string{
			"b.nix": "import ./checks/web.nix { packages.docs = 1; nodes = { }; }"}},
		{name: "another caller is not clear", loader: likeAbstract, more: map[string]string{
			"b.nix": "{ load }: load ./checks/web.nix"}},
		{name: "another listing", loader: likeAbstract, more: map[string]string{
			"b.nix": "let d = builtins.readDir ./checks; in map (n: import ./checks/${n} { }) (builtins.attrNames d)"}},
		{name: "a listing of another folder", loader: likeAbstract, known: true, more: map[string]string{
			"b.nix":       "let d = builtins.readDir ./other; in map (n: import ./other/${n} { }) (builtins.attrNames d)",
			"other/x.nix": "{ }"}},
		{name: "names of another folder", loader: likeAbstract, more: map[string]string{
			"b.nix":         "let d = builtins.readDir ./other; in map (n: import ./checks/${n} { }) (builtins.attrNames d)",
			"other/web.nix": "{ }"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"checks/default.nix": listed(tc.loader), "checks/web.nix": check}
			maps.Copy(files, tc.more)
			p := newPassedTester(t, files)
			got := p.hover("checks/web.nix", "packages.do▮cs")
			if known := strings.Contains(got, docsIs); known != tc.known {
				t.Errorf("hover: %q, want the attribute: %v", got, tc.known)
			}
			pos := p.find("checks/web.nix", "packages.do▮cs")
			to := requestDefinition(t, p.handler, p.uri("checks/web.nix"), pos.Line, pos.Character)
			if known := to != nil && strings.HasSuffix(to.URI, "/checks/default.nix"); known != tc.known {
				t.Errorf("definition: %v, want the loader: %v", to, tc.known)
			}
		})
	}
}

// A folder with a default.nix can be loaded by its name too.
func TestListedFolders(t *testing.T) {
	const list = "  dirs = lib.attrNames (lib.filterAttrs (_: t: t == \"directory\") local);\n"
	for name, loader := range map[string]string{
		"the folder":             "in map (n: import (./. + \"/${n}\") ctx) dirs\n",
		"the file":               "in map (n: import (./. + \"/${n}/default.nix\") ctx) dirs\n",
		"an interpolated file":   "in map (n: import ./${n}/default.nix ctx) dirs\n",
		"the file in a function": "  load = dir: import (dir + \"/default.nix\") ctx;\nin map (n: load (./. + \"/${n}\")) dirs\n",
		"where it exists":        "in map (n: import ./${n} ctx) (lib.filter (n: builtins.pathExists ./${n}/default.nix) dirs)\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPassedTester(t, map[string]string{"checks/default.nix": listed(list + loader), "checks/web/default.nix": check})
			if got := p.hover("checks/web/default.nix", "packages.do▮cs"); !strings.Contains(got, docsIs) {
				t.Errorf("hover = %q", got)
			}
		})
	}
	p := newPassedTester(t, map[string]string{
		"checks/default.nix": listed("in map (a: map (n: import ./${a}/${n} ctx) (lib.attrNames (builtins.readDir ./${a}))) (lib.attrNames local)\n"),
		"checks/web/a.nix":   check,
	})
	if got := p.hover("checks/web/a.nix", "packages.do▮cs"); !strings.Contains(got, docsIs) {
		t.Errorf("two levels: hover = %q", got)
	}
}

// The path may be a literal too, where the function does more than to import it.
func TestListedLiteral(t *testing.T) {
	const load = "  load = source: path: let r = import path ctx; in r // { inherit source; };\n"
	for rest, known := range map[string]bool{
		"in load \"x\" ./checks/web.nix\n":                                   true,
		"in [ (load \"x\" ./checks/web.nix) (load \"y\" ./a.nix) ]\n":        true,
		"in load \"x\" (self.path ./checks/web.nix)\n":                       false,
		"in [ (load \"x\" ./checks/web.nix) (self.f load) ]\n":               true, // it has no path to give
		"in [ (load \"x\" ./checks/web.nix) { web = ./checks/web.nix; } ]\n": false,
	} {
		loader := strings.Replace(listed(load+rest), "  local = builtins.readDir ./.;\n", "", 1)
		p := newPassedTester(t, map[string]string{"default.nix": loader, "a.nix": "{ }", "checks/web.nix": check})
		if got := p.hover("checks/web.nix", "packages.do▮cs"); strings.Contains(got, docsIs) != known {
			t.Errorf("%s: hover = %q, want known: %v", rest, got, known)
		}
	}
}

func listedTester(t *testing.T) *passedTester {
	return newPassedTester(t, map[string]string{
		"checks/default.nix": listed(likeAbstract),
		"checks/web.nix":     check,
		"checks/all.nix":     "ctx: let inherit (ctx) packages; in { a = ctx.packages.docs; b = packages.web; inherit (ctx.packages) docs; }",
		"checks/special.nix": check,
		"checks/deep.nix":    "{ packages, ... }: import ../deep.nix { inherit packages; }",
		"deep.nix":           "{ packages }: packages.docs",
		"alone.nix":          check,
	})
}

func TestListedFormals(t *testing.T) {
	p := listedTester(t)
	for _, tc := range []struct{ file, at, line string }{
		{"checks/web.nix", "lib, pack▮ages, nodes", "    packages = { inherit docs web; };"},
		{"checks/web.nix", "packages.do▮cs", "    packages = { inherit docs web; };"},
		{"checks/web.nix", "nodes.re▮f", "    nodes = { ref = self.nixosConfigurations; };"},
		{"checks/all.nix", "ct▮x: let", "  ctx = {"},
		{"checks/all.nix", "inherit (ctx) pack▮ages", "    packages = { inherit docs web; };"},
		{"checks/all.nix", "= ctx.pack▮ages.docs", "    packages = { inherit docs web; };"},
		{"checks/all.nix", "= packages.we▮b", "    packages = { inherit docs web; };"},
		{"checks/all.nix", "inherit (ctx.packages) do▮cs", "    packages = { inherit docs web; };"},
		{"deep.nix", "packages.do▮cs", "    packages = { inherit docs web; };"},
		{"checks/special.nix", "packages.do▮cs", ""},
		{"alone.nix", "packages.do▮cs", ""},
	} {
		pos := p.find(tc.file, tc.at)
		got := ""
		if to := requestDefinition(t, p.handler, p.uri(tc.file), pos.Line, pos.Character); to != nil && strings.HasSuffix(to.URI, "/checks/default.nix") {
			got = strings.Split(listed(likeAbstract), "\n")[to.Range.Start.Line]
		}
		if got != tc.line {
			t.Errorf("%s %s: definition is at %q, want %q", tc.file, tc.at, got, tc.line)
		}
	}
	got := p.hover("checks/web.nix", "lib, pack▮ages, nodes")
	for _, want := range []string{"function parameter", "Passed by `checks/default.nix`", "inherit docs web;"} {
		if !strings.Contains(got, want) {
			t.Errorf("hover = %q, want %q", got, want)
		}
	}
}

func TestListedCompletion(t *testing.T) {
	p := listedTester(t)
	for _, tc := range []struct {
		file, src string
		want      []string
	}{
		{"checks/web.nix", "{ packages, ... }: { a = packages.▮; }", []string{"docs", "web"}},
		{"checks/web.nix", "{ packages, ... }: { a = packages.d▮", []string{"docs"}},
		{"checks/web.nix", "{ nodes, ... }: [ nodes.▮ ]", []string{"ref"}},
		{"checks/web.nix", "ctx: { a = ctx.▮; }", []string{"lib", "nodes", "packages", "pkgs", "self"}},
		{"checks/web.nix", "ctx: { inherit (ctx.packages) ▮; }", []string{"docs", "web"}},
		{"checks/web.nix", "ctx: { a = ctx.packages.docs.▮; }", nil},
		{"checks/web.nix", "{ packages, ... }: { a = packages: packages.▮; }", nil},
		{"checks/special.nix", "{ packages, ... }: { a = packages.▮; }", nil},
	} {
		at := strings.Index(tc.src, cursorMark)
		src := strings.Replace(tc.src, cursorMark, "", 1)
		openDocument(t, p.handler, p.uri(tc.file), src)
		got := listLabels(requestCompletionList(t, p.handler, p.uri(tc.file), 0, at))
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.src, got, tc.want)
		}
		p.close(tc.file)
	}
}

func TestListedReferences(t *testing.T) {
	p := listedTester(t)
	ask := func(file, at string) (got []string) {
		pos := p.find(file, at)
		for _, l := range requestReferences(t, p.handler, p.uri(file), pos.Line, pos.Character, false) {
			got = append(got, strings.TrimPrefix(l.URI, p.uri("")+"/"))
		}
		slices.Sort(got)
		return slices.Compact(got)
	}
	uses := []string{"checks/all.nix", "checks/default.nix", "checks/web.nix", "deep.nix"}
	if got := ask("checks/default.nix", "inherit do▮cs web"); !slices.Equal(got, uses) {
		t.Errorf("from the loader: %v, want %v", got, uses)
	}
	if got := ask("checks/web.nix", "packages.do▮cs"); !slices.Contains(got, "checks/all.nix") || !slices.Contains(got, "deep.nix") {
		t.Errorf("from a use: %v", got)
	}
	want := []string{"checks/all.nix", "checks/deep.nix", "checks/web.nix"}
	if got := ask("checks/default.nix", "    pack▮ages = {"); !slices.Equal(got, want) {
		t.Errorf("of an argument: %v, want %v", got, want)
	}
	if got := ask("checks/web.nix", "lib, pack▮ages, nodes"); !slices.Contains(got, "checks/default.nix") {
		t.Errorf("from an argument: %v, want the loader", got)
	}
}

func TestListedFollowsChanges(t *testing.T) {
	p := listedTester(t)
	want := func(step, file string, known bool) {
		t.Helper()
		for range 2 {
			if got := p.hover(file, "packages.do▮cs"); strings.Contains(got, docsIs) != known {
				t.Errorf("%s: hover = %q, want known: %v", step, got, known)
			}
		}
	}
	want("at first", "checks/web.nix", true)
	p.write("checks/new.nix", check, 1)
	want("a new file", "checks/new.nix", true)
	p.write("checks/b.nix", "import ./web.nix { packages.docs = 2; }", 1)
	want("a new caller", "checks/web.nix", false)
	if err := os.Remove(filepath.Join(p.root, "checks", "b.nix")); err != nil {
		t.Fatal(err)
	}
	p.changed("checks/b.nix", 3)
	want("the caller is gone", "checks/web.nix", true)

	openDocument(t, p.handler, p.uri("checks/default.nix"), listed(likeAbstract))
	want("loader open", "checks/web.nix", true)
	p.edit("checks/default.nix", listed(strings.Replace(likeAbstract, "special.nix", "web.nix", 1)))
	want("left out", "checks/web.nix", false)
	want("let in", "checks/special.nix", true)
	p.edit("checks/default.nix", "\n\n"+listed(likeAbstract))
	want("back", "checks/web.nix", true)
	pos := p.find("checks/web.nix", "packages.do▮cs")
	if to := requestDefinition(t, p.handler, p.uri("checks/web.nix"), pos.Line, pos.Character); to == nil || to.Range.Start.Line != 9 {
		t.Errorf("definition after lines were added: %v, want line 9", to)
	}
	p.write("checks/web.nix", check, 2)
	p.close("checks/default.nix")
	want("closed", "checks/web.nix", true)
}

// A file that lists its own folder without leaving itself out must not go on forever.
func TestListedLoadsItself(t *testing.T) {
	p := newPassedTester(t, map[string]string{
		"checks/default.nix": "{ packages, ... }@ctx: map (n: import (./. + \"/${n}\") ctx) (builtins.attrNames (builtins.readDir ./.)) ++ [ packages.docs ]",
		"checks/web.nix":     "{ packages, ... }@ctx: map (n: import (./. + \"/${n}\") ctx) (builtins.attrNames (builtins.readDir ./.)) ++ [ packages.docs ]",
	})
	for _, file := range []string{"checks/default.nix", "checks/web.nix"} {
		if got := p.hover(file, "packages.do▮cs"); got != "" {
			t.Errorf("%s: hover = %q", file, got)
		}
	}
}

// Nothing in a loader may make the server crash or run on.
func TestListedStrangeLoaders(t *testing.T) {
	texts := []string{
		listed("in map (n: " + strings.Repeat("(", 2000) + "import (./. + \"/${n}\") ctx" + strings.Repeat(")", 2000) + ") (lib.attrNames local)\n"),
		listed("in map (n: import (./. + \"/${n}\") ctx) (" + strings.Repeat("lib.filter (n: n != \"x\") (", 1500) + "lib.attrNames local" + strings.Repeat(")", 1500) + ")\n"),
		listed("  f = n: g n; g = n: f n;\nin map (n: import (f n) ctx) (g (lib.attrNames local)) ++ [ ./. (./. + f \"x\") ]\n"),
		listed("  a = ./. + b; b = a + \"/${a}\";\nin map (n: import a ctx) (lib.attrNames (builtins.readDir a))\n"),
		listed("  f = p: f (p + \"/web.nix\");\nin [ (f ./.) (import (f \"web.nix\") ctx) ]\n"),
	}
	whole := listed(likeAbstract)
	for at := len(whole) / 4; at+7 < len(whole); at += 23 {
		texts = append(texts, whole[:at], whole[:at]+whole[at+7:])
	}
	for _, text := range texts {
		p := newPassedTester(t, map[string]string{"checks/default.nix": text, "checks/web.nix": check})
		p.hover("checks/web.nix", "packages.do▮cs")
		openDocument(t, p.handler, p.uri("checks/default.nix"), text)
		requestReferences(t, p.handler, p.uri("checks/default.nix"), 9, 25, true)
	}
}

func TestListedSymlink(t *testing.T) {
	p := listedTester(t)
	if err := os.Symlink("web.nix", filepath.Join(p.root, "checks", "link.nix")); err != nil {
		t.Skip(err)
	}
	p.changed("checks/link.nix", 1)
	// readDir says "symlink", so the filter leaves it out.
	if got := p.hover("checks/link.nix", ""); strings.Contains(got, docsIs) {
		t.Errorf("hover = %q", got)
	}
	openDocument(t, p.handler, p.uri("checks/link.nix"), check)
	at := strings.Index(check, "docs")
	if to := requestDefinition(t, p.handler, p.uri("checks/link.nix"), 0, at+1); to != nil {
		t.Errorf("definition = %v", to)
	}
}
