package datadiag

import (
	"math"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// CodeUnknownOptionRead marks a misspelled option in a read with a fallback, as in
// `config.my.optoin or 1`.
const CodeUnknownOptionRead = "unknown-option-read"

// minReadName is the shortest name that counts as misspelled. Shorter ones such as cpu
// and gpu are close to each other by chance.
const minReadName = 4

// OwnOptions is what the workspace says about the options that it declares. It is
// immutable.
type OwnOptions struct {
	index *options.Index // nil if there are none
	// unread has the paths that nobody could read, by options.Key, and below the names
	// of those in each group.
	unread map[string]bool
	below  map[string][]string
	// inUse says for each name that somebody asked about whether a file uses it.
	inUse map[string]bool
}

// NewOwnOptions returns what a check needs. See optiondecl.Result for unread and
// scopes.NamesInUse for inUse.
func NewOwnOptions(index *options.Index, unread [][]string, inUse map[string]bool) *OwnOptions {
	own := &OwnOptions{index: index, unread: map[string]bool{}, below: map[string][]string{}, inUse: inUse}
	for _, path := range unread {
		own.unread[options.Key(path)] = true
		for i, name := range path {
			group := options.Key(path[:i])
			if !slices.Contains(own.below[group], name) {
				own.below[group] = append(own.below[group], name)
			}
		}
	}
	return own
}

// OptionReads is what OptionReadDiagnostics found.
type OptionReads struct {
	Found []Diagnostic
	// UsesOwn reports that the answer depends on the options of the workspace.
	UsesOwn bool
	// Ask has the names that inUse should have. There may be a finding once it does.
	Ask []string
}

// OptionReadDiagnostics reports misspelled options in reads that have a fallback, which
// Nix then always uses. Many modules read options this way that another flake may
// declare or not, so an unknown name alone means nothing. A name counts as misspelled if
// the workspace declares options in its namespace, all options of its group are known,
// one of them is one typing mistake away, and no file uses the name in another way.
//
// nixpkgs has the options of nixpkgs. own is nil as long as nobody has looked for the
// options of the workspace. inSubmodule reports whether a module is the one of a
// submodule, where config is something else.
func OptionReadDiagnostics(tree *syntax.Tree, file *scopes.File, nixpkgs *options.Index, own *OwnOptions, inSubmodule func(scopes.OptionModule) bool) OptionReads {
	var result OptionReads
	if nixpkgs == nil || !mayReadOptions(tree.Content()) {
		return result
	}
	var findings []diag.Finding
	groups := map[string]map[string]bool{}
	reads := file.OptionReads(tree)
	for _, read := range reads {
		if len(read.Path) < 2 {
			continue
		}
		result.UsesOwn = true
		if own == nil {
			break
		}
		at, name := own.misspelling(nixpkgs, read.Path, groups)
		written := at - (len(read.Path) - len(read.Names))
		if name == "" || written < 0 || chosen(reads, read, name) {
			continue
		}
		r := read.Names[written]
		wrong := read.Path[at]
		if inSubmodule(file.OptionModuleAt(tree, r.Start)) {
			continue
		}
		used, known := own.inUse[wrong]
		if !known {
			result.Ask = append(result.Ask, wrong)
		}
		if used || !known {
			continue
		}
		findings = append(findings, diag.New(r, syntax.SeverityWarning, CodeUnknownOptionRead,
			quotedPath(read.Path[:at+1])+" is not a declared option, so this always uses the fallback; did you mean "+name+"?",
			syntax.QuoteAttr(name)))
	}
	// The guards are about reads that may fail, and take a fallback for one.
	for _, p := range diag.Publish(tree, func() *diag.Guards { return nil }, findings) {
		result.Found = append(result.Found, Diagnostic{Diagnostic: p.Diagnostic, Suggestions: p.Fixes})
	}
	return result
}

// mayReadOptions reports whether source has the words config and or, which costs much
// less than to walk its tree.
func mayReadOptions(source []byte) bool {
	config, or := false, false
	for i := 0; i < len(source) && !(config && or); i++ {
		start := i
		for i < len(source) && isNameByte(source[i]) {
			i++
		}
		switch string(source[start:i]) {
		case "config":
			config = true
		case "or":
			or = true
		}
	}
	return config && or
}

func isNameByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == '\''
}

// misspelling returns the position of the first name in path that is no option or group,
// and the name that it stands for, or "" if that is not certain. groups keeps the names
// in each group for the next call.
func (own *OwnOptions) misspelling(nixpkgs *options.Index, path []string, groups map[string]map[string]bool) (at int, name string) {
	for at, wrong := range path {
		group := path[:at]
		key := options.Key(group)
		if own.unread[key] {
			return at, ""
		}
		children, ok := groups[key]
		if !ok {
			children = own.children(nixpkgs, group)
			groups[key] = children
		}
		if isOption, ok := children[wrong]; ok {
			if isOption {
				return at, "" // what comes next is in its value
			}
			continue
		}
		if at == 0 || !syntax.IsPlainAttr(wrong) || len(wrong) < minReadName ||
			takesAny(own.index, group) || takesAny(nixpkgs, group) || real(path[:at+1]) {
			return at, ""
		}
		names := make([]string, 0, len(children))
		for name := range children {
			names = append(names, name)
		}
		near := editdist.Nearest(wrong, names)
		if len(near) != 1 || withoutDigits(near[0]) == withoutDigits(wrong) ||
			at == 1 && len(near[0]) < minServiceName && (path[0] == "services" || path[0] == "programs") {
			return at, ""
		}
		return at, near[0]
	}
	return 0, ""
}

// children returns the names in a group, and whether each is an option. At the top it
// has only the names of the workspace.
func (own *OwnOptions) children(nixpkgs *options.Index, group []string) map[string]bool {
	names := map[string]bool{}
	for i, index := range []*options.Index{own.index, nixpkgs} {
		if i > 0 && len(group) == 0 {
			break
		}
		for _, child := range index.Children(group) {
			names[child.Name] = names[child.Name] || child.IsOption
		}
	}
	for _, name := range own.below[options.Key(group)] {
		names[name] = names[name] || false
	}
	return names
}

// takesAny reports whether the names in a group are up to the user.
func takesAny(index *options.Index, group []string) bool {
	any := slices.Concat(group, []string{"\x00"}) // no list has this name
	_, ok := index.Type(any)
	return ok || len(index.Children(any)) > 0
}

// real reports whether path is known to be the name of an option that the lists lack.
func real(path []string) bool {
	name := quotedPath(path)
	return otherOptions()[name] ||
		renamed.Lookup(renamed.NixOS, math.MaxInt, name).Kind != 0 ||
		renamed.Lookup(renamed.HomeManager, math.MaxInt, name).Kind != 0
}

// withoutDigits lets ipv4 and ipv6 be two names.
func withoutDigits(name string) string {
	return strings.Map(func(r rune) rune {
		if '0' <= r && r <= '9' {
			return -1
		}
		return r
	}, name)
}

// chosen reports whether the code around read also reads name, as in
// `config.my.ports or config.my.port`. Then both names are there on purpose.
func chosen(reads []scopes.OptionRead, read scopes.OptionRead, name string) bool {
	return hasName(read.Fallback, name) || slices.ContainsFunc(reads, func(outer scopes.OptionRead) bool {
		return outer.Fallback.StartByte() < read.Fallback.StartByte() && read.Fallback.EndByte() <= outer.Fallback.EndByte() &&
			slices.Contains(outer.Path, name)
	})
}

func hasName(expr syntax.Node, name string) bool {
	return expr.Kind() == "identifier" && expr.Text() == name ||
		slices.ContainsFunc(expr.NamedChildren(), func(child syntax.Node) bool { return hasName(child, name) })
}
