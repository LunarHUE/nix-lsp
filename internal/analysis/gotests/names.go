package gotests

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Mention is the name of a test in a string.
type Mention struct {
	Name  string
	Range syntax.Range

	start, end int
	node       syntax.Node // the string
}

// Applies reports whether a file with content can name a test. It is cheap, and most files
// need nothing else.
func Applies(content []byte) bool { return mayName(string(content)) }

func mayName(text string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool {
		return hasWord(text, prefix, func(at int) bool {
			rest := text[at:]
			return hasPrefix(rest) && isWordByte(rest[len(prefix)])
		})
	})
}

// at returns the innermost node around the bytes from start to end.
func at(tree *syntax.Tree, start, end int) syntax.Node {
	node := tree.Root()
	for {
		next := syntax.Node{}
		for _, child := range node.ChildrenTouching(start) {
			if child.StartByte() <= start && end <= child.EndByte() {
				next = child
			}
		}
		if next.IsZero() {
			return node
		}
		node = next
	}
}

// NameAt returns the name at pos, if it is a whole word and not the start of a pattern.
func NameAt(tree *syntax.Tree, pos syntax.Position) (Mention, bool) {
	src, start := tree.Content(), tree.OffsetAt(pos)
	end := identifierEnd(src, start)
	for start > 0 && isWordByte(src[start-1]) {
		start--
	}
	if start == end {
		return Mention{}, false
	}
	// The n of "\nTestX" is not a part of the name.
	if backslashes := start - len(strings.TrimRight(string(src[:start]), `\`)); backslashes%2 == 1 {
		start++
	}
	name := string(src[start:end])
	if !IsName(name) || !isWhole(src, start, end) {
		return Mention{}, false
	}
	node := at(tree, start, end)
	if node.Kind() != "string_fragment" {
		return Mention{}, false
	}
	return Mention{name, syntax.Range{Start: tree.PositionAt(start), End: tree.PositionAt(end)}, start, end, node.Parent()}, true
}

// isWhole reports whether the word from start to end of a string is all of a name. In
// `^TestX[AB]` and `TestX${y}` it is not.
func isWhole(src []byte, start, end int) bool {
	if start > 0 && strings.IndexByte(`/.-}$*`, src[start-1]) >= 0 {
		return false
	}
	next := func(i int) byte {
		if end+i < len(src) {
			return src[end+i]
		}
		return ' '
	}
	switch next(0) {
	case '-', '*', '+', '?', '[', '{':
		return false
	case '(':
		return next(1) == ')'
	case '.':
		return next(1) <= ' ' || next(1) == '"' || next(1) == '\''
	case '$':
		return !isWordByte(next(1)) && next(1) != '{' && next(1) != '('
	case '\\':
		return strings.IndexByte(`nrt"\`, next(1)) >= 0
	}
	return true
}

// use is a name that must be the one of a test.
type use struct {
	name       string
	start, end int
}

// group are the names in one list, or in one pattern for `go test`.
type group struct {
	uses []use
	node syntax.Node // the list, or the string with the pattern
	// flag is where the string has the flag in front of the pattern, or -1.
	flag    int
	pattern bool
}

// groups finds the names of tests in the places that certainly hold some, if enough of the
// names exist.
func groups(tree *syntax.Tree) (found []group) {
	src := tree.Content()
	tree.Walk(func(n syntax.Node) bool {
		if list, ok := syntax.AsList(n); ok {
			if g, ok := namesIn(list); ok {
				found = append(found, g)
			}
			elements := list.Elements()
			for i := 1; i < len(elements); i++ {
				flag, ok := plain(elements[i-1])
				if text, isPlain := plain(elements[i]); ok && isPlain && lone.MatchString(flag) {
					found = appendPattern(found, elements[i], text, elements[i].StartByte()+1, -1)
				}
			}
		}
		if n.Kind() != "string_fragment" {
			return true
		}
		text := n.View()
		if !strings.Contains(text, "run") && !strings.Contains(text, "skip") || !mayName(text) {
			return true
		}
		for _, m := range flags.FindAllStringSubmatchIndex(text, -1) {
			line := strings.TrimSpace(text[strings.LastIndexByte(text[:m[2]], '\n')+1 : m[2]])
			pattern, ok := argument(src, n, n.StartByte()+m[1])
			if ok && !strings.HasPrefix(line, "#") {
				found = appendPattern(found, n.Parent(), pattern, n.StartByte()+m[1]+strings.Index(text[m[1]:], pattern), n.StartByte()+m[2])
			}
		}
		return true
	})
	return found
}

var (
	// flags matches a flag that takes a pattern, up to the pattern.
	flags = regexp.MustCompile(`(?:^|[\s"'])(--?(?:test\.)?(?:run|skip))(?:=|[ \t]+)`)
	// lone matches an argument that is such a flag.
	lone = regexp.MustCompile(`^--?(?:test\.)?(?:run|skip)$`)
)

// plain returns the text of a string that has nothing but plain text.
func plain(n syntax.Node) (string, bool) {
	text, ok := syntax.StaticName(n)
	return text, ok && n.Kind() == "string_expression" && n.EndByte()-n.StartByte() == len(text)+2
}

// namesIn returns the names in a list that has only such names, in part with a subtest or
// computed.
func namesIn(list syntax.List) (group, bool) {
	g := group{node: list.Node, flag: -1}
	for _, element := range list.Elements() {
		text, ok := plain(element)
		if !ok {
			continue
		}
		head, _, isSubtest := strings.Cut(text, "/")
		if !IsName(head) {
			return group{}, false
		}
		if !isSubtest {
			g.uses = append(g.uses, use{text, element.StartByte() + 1, element.EndByte() - 1})
		}
	}
	return g, len(g.uses) > 2
}

// argument returns the word of a shell command that starts at from in fragment, without
// its quotes, if that is all of it.
func argument(src []byte, fragment syntax.Node, from int) (string, bool) {
	text := src[from:fragment.EndByte()]
	if len(text) == 0 {
		return "", false
	}
	end := 0
	if quote := text[0]; quote == '\'' || quote == '"' {
		text = text[1:]
		if end = strings.IndexByte(string(text), quote); end < 0 {
			return "", false
		}
		from += end + 2
	} else {
		if end = strings.IndexAny(string(text), " \t\r\n;"); end < 0 {
			end = len(text)
		}
		from += end
	}
	// What comes next must not belong to the word.
	if from < fragment.EndByte() && strings.IndexByte(" \t\r\n;)&|\"", src[from]) < 0 ||
		from == fragment.EndByte() && fragment.EndByte() != fragment.Parent().EndByte()-quoteLength(fragment.Parent()) {
		return "", false
	}
	return string(text[:end]), true
}

func quoteLength(n syntax.Node) int {
	if n.Kind() == "indented_string_expression" {
		return 2
	}
	return 1
}

// appendPattern adds the names in pattern, which starts at start, if it matches nothing
// but whole names.
func appendPattern(found []group, node syntax.Node, pattern string, start, flag int) []group {
	g := group{node: node, flag: flag, pattern: true}
	inner, grouped := strings.CutPrefix(pattern, "^(")
	if grouped {
		inner, grouped = strings.CutSuffix(inner, ")$")
	}
	if grouped {
		start += len("^(")
	} else {
		inner = pattern
	}
	for word := range strings.SplitSeq(inner, "|") {
		from, name := start, word
		start += len(word) + 1
		if !grouped {
			var front, back bool
			name, front = strings.CutPrefix(name, "^")
			name, back = strings.CutSuffix(name, "$")
			if !front || !back {
				return found
			}
			from++
		}
		if !IsName(name) {
			return found
		}
		g.uses = append(g.uses, use{name, from, from + len(name)})
	}
	return append(found, g)
}

// packageNames are the attributes that say which packages to test.
var packageNames = regexp.MustCompile(`(?i)^(go|test)?(packages?|pkgs?)$`)

// packageWords returns the packages that the code around g names, such as `./tools/x`. It
// returns none if any of them is not known.
func (g group) packageWords(tree *syntax.Tree, names *scopes.File) []string {
	if g.flag >= 0 {
		if words := commandWords(g.node, g.flag); len(words) > 0 {
			return words
		}
	}
	return argumentWords(tree, names, g.node)
}

// commandWords returns the packages in the shell command around the offset flag.
func commandWords(node syntax.Node, flag int) []string {
	text := node.View()
	flag -= node.StartByte()
	if changesDir.MatchString(text) {
		return nil
	}
	from := strings.LastIndexByte(text[:flag], '\n') + 1
	for from > 1 && strings.HasSuffix(strings.TrimRight(text[:from-1], " \t\r"), `\`) {
		from = strings.LastIndexByte(text[:from-1], '\n') + 1
	}
	to := flag
	for {
		end := strings.IndexByte(text[to:], '\n')
		if end < 0 {
			to = len(text)
			break
		}
		line := strings.TrimRight(text[to:to+end], " \t\r")
		to += end + 1
		if !strings.HasSuffix(line, `\`) {
			break
		}
	}
	var words []string
	seen := false
	for _, at := range shellWords.FindAllStringIndex(text[from:to], -1) {
		word := text[from+at[0] : from+at[1]]
		isEnd := separator.MatchString(word)
		if from+at[0] <= flag && flag < from+at[1] {
			seen = true
		}
		switch {
		case isEnd && seen && from+at[0] > flag && !strings.ContainsAny(word, `^$(`):
			return words
		case isEnd && !seen:
			words = nil
		case strings.HasPrefix(word, "./"):
			words = append(words, strings.TrimRight(word, `;"')`))
		}
		if strings.HasSuffix(word, ";") {
			if seen && from+at[0] > flag {
				return words
			} else if !seen {
				words = nil
			}
		}
	}
	return words
}

var (
	changesDir = regexp.MustCompile(`\b(cd|pushd)\s`)
	shellWords = regexp.MustCompile(`[^\s]+`)
	separator  = regexp.MustCompile(`^(&&|\|\||\||;|>|2>&1)$`)
)

// argumentWords returns the packages in the attributes next to node.
func argumentWords(tree *syntax.Tree, names *scopes.File, node syntax.Node) (words []string) {
	for _, set := range setsAround(tree, names, node, 0) {
		if set.IsZero() {
			return nil
		}
		var here []string
		for _, bindings := range set.NamedChildren() {
			for _, entry := range bindings.NamedChildren() {
				b, ok := syntax.AsBinding(entry)
				if !ok {
					continue
				}
				path, ok := syntax.StaticPath(b.AttrPath())
				if !ok || len(path) != 1 || !packageNames.MatchString(path[0]) {
					continue
				}
				text, ok := plain(valueOf(names, b.Expression()))
				if !ok || text == "" {
					return nil
				}
				here = append(here, strings.Fields(text)...)
			}
		}
		if len(here) == 0 {
			return nil
		}
		words = append(words, here...)
	}
	return words
}

// valueOf follows a name to what a let binds it to.
func valueOf(names *scopes.File, n syntax.Node) syntax.Node {
	for range 5 {
		n = syntax.Unwrap(n)
		if n.Kind() != "variable_expression" {
			break
		}
		b := bindingOf(names, n)
		if b == nil {
			break
		}
		n = b.Value
	}
	return n
}

// bindingOf returns the only definition of a variable, if this file has its value.
func bindingOf(names *scopes.File, variable syntax.Node) *scopes.Binding {
	r := names.ReferenceAt(variable.Range().Start)
	if r == nil || r.Target == nil || r.Target.Dotted || r.Target.Value.IsZero() ||
		r.Target.Kind != scopes.LetBinding && r.Target.Kind != scopes.RecAttr {
		return nil
	}
	return r.Target
}

// setsAround returns the innermost attribute set around node. If a let gives node a name,
// it returns those around each use. A zero node stands for one without.
func setsAround(tree *syntax.Tree, names *scopes.File, node syntax.Node, depth int) []syntax.Node {
	for n := node; !n.IsZero(); n = n.Parent() {
		if n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression" {
			return []syntax.Node{n}
		}
		b, uses := names.NamedUses(tree, n)
		if b == nil || b.Kind != scopes.LetBinding {
			continue
		}
		var sets []syntax.Node
		for _, use := range uses {
			if depth > 2 || len(sets) > 20 {
				return nil
			}
			sets = append(sets, setsAround(tree, names, use, depth+1)...)
		}
		return sets
	}
	return []syntax.Node{{}}
}

// foldersOf finds the packages on disk. A path can start at any folder above the Nix file, but
// only one of them may have it.
func foldersOf(root, file string, words []string) (found []folder) {
	for _, word := range words {
		rel, below := strings.CutSuffix(word, "/...")
		if !strings.HasPrefix(rel, "./") || strings.Contains(rel, "...") {
			return nil
		}
		if rel = filepath.Clean(filepath.FromSlash(rel)); !filepath.IsLocal(rel) || rel == "." {
			return nil
		}
		var dirs []string
		for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
			if isDir(filepath.Join(dir, rel)) {
				dirs = append(dirs, filepath.Join(dir, rel))
			}
			if dir == root || len(dir) <= len(root) {
				break
			}
		}
		if len(dirs) != 1 {
			return nil
		}
		found = append(found, folder{dirs[0], below})
	}
	return found
}

// fetches matches the start of a fetcher, such as fetchFromGitHub.
var fetches = regexp.MustCompile(`^fetch([A-Z]\w*|git|zip|url|patch|hg|svn|cvs|pijul|fossil)\b`)

// outside reports whether text has a sign that tests may come from elsewhere. The checks
// before the regular expression matter: this runs on each edit.
func outside(text string) bool {
	return strings.Contains(text, "importCargoLock") || strings.Contains(text, "git clone") ||
		hasWord(text, "fetch", func(at int) bool {
			return (at == 0 || !isWordByte(text[at-1])) && fetches.MatchString(text[at:])
		})
}

// written reports whether text has a sign that a build writes test files.
func written(text string) bool {
	return strings.Contains(text, "go generate") ||
		hasWord(text, "_test.go", func(at int) bool { return at > 0 && (isWordByte(text[at-1]) || text[at-1] == '-') }) ||
		hasWord(text, "func ", func(at int) bool { return hasPrefix(text[at+len("func "):]) })
}

// hasWord reports whether word is in text at a place that is fine.
func hasWord(text, word string, fine func(at int) bool) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		if fine(from + i) {
			return true
		}
		from += i + len(word)
	}
}

// foreign reports whether what node names may not be from the workspace.
func foreign(tree *syntax.Tree, names *scopes.File, node syntax.Node) bool {
	if outside(string(tree.Content())) {
		return true
	}
	nodes := []syntax.Node{node}
	for i := 0; i < len(nodes); i++ {
		if len(nodes) > 50 {
			return true
		}
		build := tree.Root() // what makes one derivation
		sets := 0
		for n := nodes[i]; !n.IsZero(); n = n.Parent() {
			if b, ok := syntax.AsBinding(n); ok {
				build = n
				if n.Parent().Parent().Kind() != "let_expression" {
					continue
				}
				named, uses := names.NamedUses(tree, b.Expression())
				if named == nil {
					return true
				}
				for _, use := range uses {
					if !slices.ContainsFunc(nodes, func(known syntax.Node) bool { return known.StartByte() == use.StartByte() }) {
						nodes = append(nodes, use)
					}
				}
			}
			if n.Kind() == "attrset_expression" || n.Kind() == "rec_attrset_expression" {
				if !ownSource(names, n) {
					return true
				}
				call := callWith(n)
				if sets++; !call.IsZero() {
					build = call
				} else if sets == 1 {
					build = n // perhaps the arguments of a call elsewhere
				} else {
					break // a collection of builds
				}
			}
		}
		if written(build.View()) {
			return true
		}
	}
	return false
}

// callWith returns the call that set is an argument of, also as in
// `f (final: { } // { })`, or a zero node.
func callWith(set syntax.Node) syntax.Node {
	for n := set.Parent(); !n.IsZero(); n = n.Parent() {
		switch n.Kind() {
		case "apply_expression":
			return n
		case "parenthesized_expression", "function_expression", "binary_expression":
		default:
			return syntax.Node{}
		}
	}
	return syntax.Node{}
}

// ownSource reports whether the src in set, if it has one, looks like a part of the
// workspace.
func ownSource(names *scopes.File, set syntax.Node) bool {
	for _, bindings := range set.NamedChildren() {
		for _, entry := range bindings.NamedChildren() {
			if b, ok := syntax.AsBinding(entry); ok {
				path, _ := syntax.StaticPath(b.AttrPath())
				if len(path) == 1 && (path[0] == "src" || path[0] == "srcs") && !ownValue(names, b.Expression(), 0) {
					return false
				}
				continue
			}
			from := entry.ChildByFieldName("expression")
			for _, name := range entry.ChildByFieldName("attrs").NamedChildren() {
				if text := name.Text(); text != "src" && text != "srcs" {
					continue
				}
				if entry.Kind() != "inherit" || !from.IsZero() || !ownValue(names, name, 0) {
					return false
				}
			}
		}
	}
	return true
}

var (
	inputs = regexp.MustCompile(`\b(inputs|sources)\b`)
	// ownRoots are the names of parameters that hold the workspace.
	ownRoots = regexp.MustCompile(`^self$|[rR]oot$`)
)

func ownValue(names *scopes.File, n syntax.Node, depth int) bool {
	if n = syntax.Unwrap(n); depth > 5 || inputs.MatchString(n.View()) {
		return false
	}
	if selected, ok := syntax.AsSelectExpr(n); ok {
		return ownValue(names, selected.ChildByFieldName("expression"), depth+1)
	}
	switch n.Kind() {
	case "variable_expression", "identifier":
		if b := bindingOf(names, n); b != nil {
			return ownValue(names, b.Value, depth+1)
		}
		return ownRoots.MatchString(n.Text())
	case "binary_expression":
		return ownValue(names, n.ChildByFieldName("left"), depth+1)
	case "string_expression", "indented_string_expression":
		for _, part := range n.NamedChildren() {
			if part.Kind() == "interpolation" {
				for _, inner := range part.NamedChildren() {
					return ownValue(names, inner, depth+1)
				}
			}
		}
	}
	return true
}
