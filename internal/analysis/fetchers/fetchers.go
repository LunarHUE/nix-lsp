// Package fetchers works out, from the source alone, what a fixed-output fetcher
// call downloads and how its hash is written. It runs nothing and reads no other
// file. Anything it cannot prove makes it decline: a wrong address would give the
// user a wrong hash.
package fetchers

import (
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Method is what a fetcher hashes.
type Method int

const (
	// File hashes the downloaded file.
	File Method = iota
	// Unpack hashes the unpacked archive, without its single top directory.
	Unpack
	// Git hashes a checkout.
	Git
)

// Fetch is one fetcher call.
type Fetch struct {
	Fetcher string
	Method  Method
	// URL is http or https, with no user name, and safe to pass to a program.
	URL string
	// Ref is a full commit hash or starts with "refs/". Only Git has one.
	Ref string
	// Submodules says the fetcher includes the submodules, if there are any.
	Submodules bool
	Hash       HashField
}

// Safe reports whether f can go on a command line and names something to
// download over http or https.
func (f Fetch) Safe() bool {
	if !isSafeURL(f.URL) || f.Hash.Algo.size() == 0 {
		return false
	}
	if f.Method != Git {
		return f.Ref == ""
	}
	// The address becomes part of a flake reference, where these characters have a
	// meaning. The command for it knows only sha256.
	return !strings.ContainsAny(f.URL, "?&#%") && f.Hash.Algo == SHA256 &&
		(isCommit(f.Ref) || strings.HasPrefix(f.Ref, "refs/") && isRevision(f.Ref))
}

// At returns the fetcher call around pos. It reports false when there is none or
// when any part of what the innermost one downloads is not certain.
func At(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (Fetch, bool) {
	if tree == nil || file == nil {
		return Fetch{}, false
	}
	e := &evaluator{tree: tree, file: file}
	for _, node := range nodesAt(tree, tree.OffsetAt(pos)) {
		for ; !node.IsZero(); node = node.Parent() {
			function, argument, ok := syntax.Application(node)
			if !ok {
				continue
			}
			if name, spec, ok := e.fetcher(function); ok {
				return e.fetch(name, spec, argument)
			}
		}
	}
	return Fetch{}, false
}

// BuildHashAt returns the hash at pos that only a build can compute: vendorHash,
// cargoHash or npmDepsHash. The build runs code from the file, so this package
// has no way to get it. See server.buildHasher for where one plugs in.
func BuildHashAt(tree *syntax.Tree, pos syntax.Position) (HashField, bool) {
	if tree == nil {
		return HashField{}, false
	}
	for _, node := range nodesAt(tree, tree.OffsetAt(pos)) {
		for !node.IsZero() && node.Kind() != "binding" {
			node = node.Parent()
		}
		path, ok := syntax.StaticPath(node.ChildByFieldName("attrpath"))
		if !ok || len(path) != 1 {
			continue
		}
		switch path[0] {
		case "vendorHash", "cargoHash", "npmDepsHash":
			return hashField(path[0], node.ChildByFieldName("expression"))
		}
	}
	return HashField{}, false
}

// nodesAt returns the innermost nodes at offset: the one that starts there or
// contains it, then the one that ends there when that is another.
func nodesAt(tree *syntax.Tree, offset int) []syntax.Node {
	var before, after syntax.Node
	tree.Walk(func(n syntax.Node) bool {
		if n != tree.Root() && (offset < n.StartByte() || offset > n.EndByte()) {
			return false
		}
		if n.Parent() == before {
			before = n
		}
		after = n
		return true
	})
	if before == after {
		return []syntax.Node{after}
	}
	return []syntax.Node{after, before}
}

// spec is what is known about one fetcher.
type spec struct {
	// hashes are the attributes a hash can be in.
	hashes []string
	// ignored arguments do not change what is downloaded or hashed.
	ignored []string
	// plain arguments are fine as long as they have one of these values.
	plain map[string][]string
	// read are the arguments resolve looks at. Any other one is declined.
	read    []string
	resolve func(*arguments) Fetch
}

var (
	hashNames    = []string{"hash", "sha256", "sha512"}
	packageNames = []string{"name", "pname", "version", "meta", "passthru"}
	off          = []string{"false"}
	unset        = []string{"false", "null"}
)

var gitOptions = map[string][]string{
	"private": off, "fetchSubmodules": off, "deepClone": off, "leaveDotGit": unset, "fetchLFS": off,
	"forceFetchGit": off, "sparseCheckout": {"[]", "null"}, "rootDir": {`""`}, "postFetch": {`""`}, "postCheckout": {`""`},
}

func with(base map[string][]string, name string, values ...string) map[string][]string {
	result := map[string][]string{name: values}
	for k, v := range base {
		if k != name {
			result[k] = v
		}
	}
	return result
}

func without(base map[string][]string, name string) map[string][]string {
	result := with(base, name)
	delete(result, name)
	return result
}

// builtinFetchers are in `builtins`, nixpkgsFetchers in nixpkgs.
var (
	builtinFetchers = map[string]spec{
		"fetchurl":     {hashes: []string{"sha256"}, ignored: []string{"name"}, read: []string{"url"}, resolve: file},
		"fetchTarball": {hashes: []string{"sha256"}, ignored: []string{"name"}, read: []string{"url"}, resolve: archive},
	}
	nixpkgsFetchers = map[string]spec{
		"fetchurl": {
			hashes: hashNames, ignored: packageNames, read: []string{"url", "urls"}, resolve: file,
			plain: map[string][]string{"executable": off, "recursiveHash": off, "downloadToTemp": off, "postFetch": {`""`}},
		},
		"fetchzip": {
			hashes: hashNames, ignored: packageNames, read: []string{"url", "urls"}, resolve: archive,
			plain: map[string][]string{"stripRoot": {"true"}, "postFetch": {`""`}, "extraPostFetch": {`""`}},
		},
		"fetchFromGitHub": {
			hashes: hashNames, ignored: packageNames, plain: gitOptions,
			read: []string{"owner", "repo", "rev", "tag", "githubBase"}, resolve: gitHub,
		},
		"fetchFromGitea": {
			hashes: hashNames, ignored: packageNames, plain: gitOptions,
			read: []string{"owner", "repo", "rev", "tag", "domain"}, resolve: gitea,
		},
		"fetchFromForgejo": {
			hashes: hashNames, ignored: packageNames, plain: gitOptions,
			read: []string{"owner", "repo", "rev", "tag", "domain"}, resolve: gitea,
		},
		"fetchFromCodeberg": {
			hashes: hashNames, ignored: packageNames, plain: gitOptions,
			read: []string{"owner", "repo", "rev", "tag"}, resolve: codeberg,
		},
		"fetchFromGitLab": {
			hashes: hashNames, ignored: packageNames, plain: gitOptions,
			read: []string{"group", "owner", "repo", "rev", "tag", "domain", "protocol"}, resolve: gitLab,
		},
		"fetchFromSourcehut": {
			hashes: hashNames, ignored: packageNames, plain: with(gitOptions, "vc", `"git"`),
			read: []string{"owner", "repo", "rev", "tag", "domain"}, resolve: sourcehut,
		},
		"fetchgit": {
			hashes: hashNames, ignored: packageNames, plain: without(gitOptions, "fetchSubmodules"),
			read: []string{"url", "rev", "tag", "fetchSubmodules"}, resolve: git,
		},
	}
)

func file(a *arguments) Fetch    { return Fetch{Method: File, URL: a.address()} }
func archive(a *arguments) Fetch { return Fetch{Method: Unpack, URL: a.address()} }

func gitHub(a *arguments) Fetch { return a.forge(a.host("githubBase", "github.com")) }
func gitea(a *arguments) Fetch  { return a.forge(a.host("domain", "")) }

func codeberg(a *arguments) Fetch { return a.forge("codeberg.org") }

func (a *arguments) forge(host string) Fetch {
	return Fetch{Method: Unpack, URL: "https://" + host + "/" + a.name("owner") + "/" + a.name("repo") + "/archive/" + a.revision("refs/tags/") + ".tar.gz"}
}

func sourcehut(a *arguments) Fetch {
	owner, found := strings.CutPrefix(a.required("owner"), "~")
	a.check(found && isName(owner))
	return Fetch{Method: Unpack, URL: "https://git." + a.host("domain", "sr.ht") + "/~" + owner + "/" + a.name("repo") + "/archive/" + a.revision("") + ".tar.gz"}
}

func gitLab(a *arguments) Fetch {
	slug := a.required("owner") + "/" + a.required("repo")
	if group := a.optional("group", ""); group != "" {
		slug = group + "/" + slug
	}
	for part := range strings.SplitSeq(slug, "/") {
		a.check(isName(part))
	}
	protocol := a.optional("protocol", "https")
	slug = strings.NewReplacer(".", "%2E", "/", "%2F").Replace(slug)
	ref := strings.NewReplacer("+", "%2B", "/", "%2F").Replace(a.revision("refs/tags/"))
	return Fetch{Method: Unpack, URL: protocol + "://" + a.host("domain", "gitlab.com") + "/api/v4/projects/" + slug + "/repository/archive.tar.gz?sha=" + ref}
}

func git(a *arguments) Fetch {
	f := Fetch{Method: Git, URL: a.required("url"), Ref: a.revision("refs/tags/"), Submodules: true}
	if a.has("fetchSubmodules") {
		f.Submodules = !a.isLiteral("fetchSubmodules", "false")
		a.check(!f.Submodules || a.isLiteral("fetchSubmodules", "true"))
	}
	return f
}

// fetcher returns what function is, when it is certain to be a known fetcher.
func (e *evaluator) fetcher(function syntax.Node) (string, spec, bool) {
	function = unparen(function)
	name, set, from := "", builtinFetchers, syntax.Node{}
	switch function.Kind() {
	case "variable_expression":
		name = function.Text()
		if _, known := nixpkgsFetchers[name]; !known && name != "fetchTarball" {
			return "", spec{}, false
		}
		ref := e.file.ReferenceAt(function.Range().Start)
		if ref == nil {
			return "", spec{}, false
		}
		switch {
		case ref.Target == nil && ref.WithUncertain, ref.Target != nil && ref.Target.Kind == scopes.FormalParam:
			set = nixpkgsFetchers
		case ref.Target != nil && ref.Target.Kind == scopes.Builtin:
		case ref.Target != nil && ref.Target.Kind == scopes.InheritEntry:
			from = e.inheritSource(ref.Target)
		default:
			return "", spec{}, false
		}
	case "select_expression":
		path, ok := syntax.StaticPath(function.ChildByFieldName("attrpath"))
		if !ok || !function.ChildByFieldName("default").IsZero() {
			return "", spec{}, false
		}
		name, from = path[len(path)-1], function.ChildByFieldName("expression")
		if len(path) > 1 {
			if !isPackageSet(path[len(path)-2]) {
				return "", spec{}, false
			}
			set, from = nixpkgsFetchers, syntax.Node{}
		}
	}
	if !from.IsZero() && !e.file.IsBuiltins(from) {
		set = nixpkgsFetchers
		if !isPackageSet(lastName(from)) {
			return "", spec{}, false
		}
	}
	found, ok := set[name]
	return name, found, ok
}

// inheritSource returns x for a name from `inherit (x) name;`.
func (e *evaluator) inheritSource(b *scopes.Binding) syntax.Node {
	node := nodesAt(e.tree, e.tree.OffsetAt(b.NameRange.Start))[0]
	for !node.IsZero() && node.Kind() != "inherit_from" && node.Kind() != "binding_set" {
		node = node.Parent()
	}
	if node.Kind() != "inherit_from" {
		return syntax.Node{}
	}
	return node.ChildByFieldName("expression")
}

// isPackageSet goes by the name, which is all a single file has.
func isPackageSet(name string) bool {
	switch name {
	case "final", "prev", "self", "super", "buildPackages":
		return true
	}
	return strings.Contains(name, "pkgs")
}

// lastName is the name of a variable or of the last attribute selected.
func lastName(n syntax.Node) string {
	n = unparen(n)
	switch n.Kind() {
	case "variable_expression":
		return n.Text()
	case "select_expression":
		if path, ok := syntax.StaticPath(n.ChildByFieldName("attrpath")); ok {
			return path[len(path)-1]
		}
	}
	return ""
}

func (e *evaluator) fetch(name string, spec spec, argument syntax.Node) (Fetch, bool) {
	set := unparen(argument)
	if !isSet(set) || set.HasError() {
		return Fetch{}, false
	}
	a := &arguments{evaluator: e, set: set, names: map[string]bool{}}
	hashes := 0
	for _, entry := range set.Entries() {
		var names []string
		var ok bool
		if entry.Kind() == "binding" {
			names, ok = syntax.StaticPath(entry.ChildByFieldName("attrpath"))
			if ok && len(names) > 1 {
				if !slices.Contains(spec.ignored, names[0]) {
					return Fetch{}, false
				}
				continue
			}
		} else {
			names, ok = syntax.StaticPath(entry.ChildByFieldName("attrs"))
		}
		if !ok {
			return Fetch{}, false
		}
		for _, name := range names {
			switch {
			case a.names[name]:
				return Fetch{}, false
			case slices.Contains(spec.ignored, name), slices.Contains(spec.read, name):
			case slices.Contains(spec.hashes, name):
				hashes++
				a.hash, ok = hashField(name, entry.ChildByFieldName("expression"))
				if !ok || entry.Kind() != "binding" {
					return Fetch{}, false
				}
			case len(spec.plain[name]) > 0:
				if !a.isLiteral(name, spec.plain[name]...) {
					return Fetch{}, false
				}
			default:
				return Fetch{}, false
			}
			a.names[name] = true
		}
	}
	if hashes != 1 {
		return Fetch{}, false
	}
	f := spec.resolve(a)
	f.Fetcher, f.Hash = name, a.hash
	if a.failed || !f.Safe() {
		return Fetch{}, false
	}
	return f, true
}

// hashField reads the hash written in value. An empty or malformed hash counts,
// since people write one to be told the right one.
func hashField(attr string, value syntax.Node) (HashField, bool) {
	value = unparen(value)
	h := HashField{Attr: attr, Algo: SHA256, Range: value.Range()}
	if attr == "sha256" {
		h.form = nix32
	}
	if attr == "sha512" {
		h.Algo, h.form = SHA512, nix32
	}
	switch value.Kind() {
	case "string_expression":
		text, ok := syntax.StaticName(value)
		if !ok {
			return HashField{}, false
		}
		h.value = text
		if algo, _, found := strings.Cut(strings.Replace(text, ":", "-", 1), "-"); found {
			switch {
			case Algo(algo).size() == 0:
				return HashField{}, false
			case attr != "sha256" && attr != "sha512":
				h.Algo = Algo(algo)
			case Algo(algo) != h.Algo:
				return HashField{}, false
			}
		}
		if _, form, prefix, ok := parseDigest(h.Algo, text); ok {
			h.form, h.prefix = form, prefix
		}
	case "variable_expression", "select_expression":
		switch lastName(value) {
		case "fakeHash", "fakeSha256":
			if h.Algo != SHA256 {
				return HashField{}, false
			}
		case "fakeSha512":
			if attr == "sha256" {
				return HashField{}, false
			}
			h.Algo = SHA512
		default:
			return HashField{}, false
		}
	default:
		return HashField{}, false
	}
	return h, true
}
