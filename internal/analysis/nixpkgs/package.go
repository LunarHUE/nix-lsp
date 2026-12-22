package nixpkgs

import (
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	topLevel    = "pkgs/top-level/"
	allPackages = topLevel + "all-packages.nix"
)

// topLists lists the files that define top-level names. The last two have the
// helpers, such as writeText and callPackage, which are no packages.
var topLists = []string{
	allPackages, topLevel + "aliases.nix", "pkgs/build-support/trivial-builders", topLevel + "splice.nix",
}

// packageSets lists the files that define the packages of a set, in the order Nix
// lets them win. all-packages.nix leads to these sets through an interpreter's
// passthru, which takes evaluation to follow.
var packageSets = []struct {
	name  *regexp.Regexp
	files []string
}{
	{regexp.MustCompile(`^(python3\d*|pypy3\d*)Packages$`), []string{topLevel + "python-packages.nix", topLevel + "python-aliases.nix"}},
	{regexp.MustCompile(`^perl5?\d*Packages$`), []string{topLevel + "perl-packages.nix"}},
	{regexp.MustCompile(`^ocamlPackages(_\w+)?$`), []string{topLevel + "ocaml-packages.nix"}},
	{regexp.MustCompile(`^lua(5_?\d|jit)?Packages$`), []string{topLevel + "lua-packages.nix", "pkgs/development/lua-modules/generated-packages.nix"}},
	{regexp.MustCompile(`^rubyPackages(_\w+)?$`), []string{topLevel + "ruby-packages.nix"}},
	{regexp.MustCompile(`^linuxPackages(_\w+)?$`), []string{topLevel + "linux-kernels.nix"}},
	{regexp.MustCompile(`^octavePackages$`), []string{topLevel + "octave-packages.nix"}},
	{regexp.MustCompile(`^coqPackages(_\w+)?$`), []string{topLevel + "coq-packages.nix"}},
	{regexp.MustCompile(`^rocqPackages(_\w+)?$`), []string{topLevel + "rocq-packages.nix"}},
	{regexp.MustCompile(`^qt6Packages$`), []string{topLevel + "qt6-packages.nix"}},
	{regexp.MustCompile(`^libsForQt5$`), []string{topLevel + "qt5-packages.nix"}},
	{regexp.MustCompile(`^darwin$`), []string{topLevel + "darwin-packages.nix"}},
	{regexp.MustCompile(`^kodiPackages$`), []string{topLevel + "kodi-packages.nix"}},
	{regexp.MustCompile(`^nodePackages(_latest)?$`), []string{"pkgs/development/node-packages/node-packages.nix"}},
	{regexp.MustCompile(`^vimPlugins$`), []string{"pkgs/applications/editors/vim/plugins/generated.nix", "pkgs/applications/editors/vim/plugins/aliases.nix"}},
}

// Package returns where the package at an attribute path under pkgs is defined:
// the file that callPackage loads, or else the binding of the name. It knows
// top-level names, the packages of the sets that all-packages.nix loads from one
// file or packageSets lists, and the members of a file that is a set of functions,
// such as dockerTools.
func (s *Source) Package(path []string) (file string, r syntax.Range, ok bool) {
	if len(path) == 3 && path[1] == "pkgs" {
		path = []string{path[0] + "Packages", path[2]} // python3.pkgs is python3Packages
	}
	switch len(path) {
	case 1:
		if file, ok := s.byName(path[0]); ok {
			return file, syntax.Range{}, true
		}
		return s.listed(topLists, path[0])
	case 2:
		for _, set := range packageSets {
			if set.name.MatchString(path[0]) {
				return s.listed(set.files, path[1])
			}
		}
		name, isSet, ok := s.setFile(path[0])
		if isSet {
			return s.listed([]string{name}, path[1])
		}
		if ok {
			return s.written(name, path[1:], maxSteps)
		}
	}
	return "", syntax.Range{}, false
}

// byName returns the file of a package in pkgs/by-name.
func (s *Source) byName(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, `/\.`) {
		return "", false
	}
	shard := strings.ToLower(name[:min(2, len(name))])
	return s.locate("pkgs/by-name/" + shard + "/" + name + "/package.nix")
}

// listed finds name in the main set of the first of files that has it.
func (s *Source) listed(files []string, name string) (string, syntax.Range, bool) {
	for _, list := range files {
		file, src, ok := s.read(list)
		if !ok {
			continue
		}
		e, at, ok := find(src, mainSet(src), name)
		if !ok {
			continue
		}
		if !e.isInherit(src) {
			if target, ok := s.resolve(file, called(e.value(src))); ok {
				if file, r, ok := s.whole(target); ok {
					return file, r, true
				}
			}
		}
		return file, rangeOf(src, at), true
	}
	return "", syntax.Range{}, false
}

// setFile returns the file that all-packages.nix loads for name. It is a package set
// if the binding is `name = recurseIntoAttrs (callPackage ./file { });`. Without
// recurseIntoAttrs the value is more likely a package.
func (s *Source) setFile(name string) (set string, isSet, ok bool) {
	file, src, ok := s.read(allPackages)
	if !ok {
		return "", false, false
	}
	e, _, ok := find(src, mainSet(src), name)
	if !ok || e.isInherit(src) {
		return "", false, false
	}
	value := e.value(src)
	function, _, ok := syntax.Application(syntax.Unwrap(value))
	isSet = ok && strings.HasSuffix(function.Text(), "ecurseIntoAttrs")
	set, ok = s.resolve(file, called(value))
	return set, isSet && ok, ok
}

// called returns the path literal that value loads: that of `callPackage ./x { }`,
// also through a function that returns its argument. It is zero for any other
// expression, including `(callPackage ./x { }).y`.
func called(value syntax.Node) syntax.Node {
	for {
		value = syntax.Unwrap(value)
		function, argument, ok := syntax.Application(value)
		if !ok {
			return syntax.Node{}
		}
		switch lastName(function) {
		case "recurseIntoAttrs", "dontRecurseIntoAttrs", "lowPrio", "hiPrio":
			value = argument
			continue
		}
		// callPackage takes the path first, so it is the innermost application.
		for {
			inner, first, ok := syntax.Application(syntax.Unwrap(function))
			if !ok {
				break
			}
			function, argument = inner, first
		}
		switch lastName(function) {
		case "callPackage", "callPackages", "callLibs", "import":
			return syntax.Unwrap(argument)
		}
		return syntax.Node{}
	}
}

// lastName returns the last name of `a.b.c`, or "" for another expression.
func lastName(n syntax.Node) string {
	names := selection(n)
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1]
}

// selection returns the names of `a.b.c`, or none for another expression.
func selection(n syntax.Node) []string {
	n = syntax.Unwrap(n)
	switch n.Kind() {
	case "variable_expression":
		return []string{n.Text()}
	case "select_expression":
		base := selection(n.ChildByFieldName("expression"))
		path, ok := syntax.StaticPath(n.ChildByFieldName("attrpath"))
		if len(base) > 0 && ok && n.ChildByFieldName("default").IsZero() {
			return append(base, path...)
		}
	}
	return nil
}
