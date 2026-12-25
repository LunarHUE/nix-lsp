package server

import (
	"bytes"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/imports"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// passedcalls.go finds the calls of the function that a file is. It must see every
// way in which a file can be loaded, because a call that it cannot read may pass
// something else.

// pathMentions has what the text of a file says about other files. Paths have slashes.
type pathMentions struct {
	paths []string // where the path literals lead
	built []pathPattern
	texts []string // the strings that can be the names of files
	// reads says that code lists a folder, and walks that it lists all below one.
	reads, walks bool
}

// pathPattern is a path that code puts together. It starts with start, has middle
// somewhere, and ends with end. A string has only the end if it is all there is of it.
type pathPattern struct {
	start, middle, end string
	added              bool // it is a sum with a value, which has its own slash
	deep               bool // it has several values with a slash between them
	at                 int  // the offset in the file
}

// leadsTo reports whether the pattern can be target. A value is taken for one name,
// unless one of texts has the names that it stands for. If nothing says which folder the
// path is in, only texts can tell.
func (p *pathPattern) leadsTo(target string, texts []string) bool {
	if !strings.HasPrefix(target, p.start) || !strings.HasSuffix(target, p.end) {
		return false
	}
	rest := target[len(p.start):]
	if p.middle != "" {
		// The way to the workspace can have the same names.
		i := strings.LastIndex(rest, p.middle)
		if i < 0 {
			return false
		}
		rest = rest[i+len(p.middle):]
	}
	anywhere := p.start == "" && p.middle == ""
	if anywhere && strings.Contains(p.end, "/") || !anywhere && (p.deep || !strings.Contains(strings.Trim(strings.TrimSuffix(rest, p.end), "/"), "/")) {
		return true
	}
	return slices.ContainsFunc(texts, func(text string) bool {
		return p.added == strings.HasPrefix(text, "/") && strings.HasSuffix(strings.TrimSuffix(target, p.end), "/"+strings.Trim(text, "/"))
	})
}

// valueIn returns the text of target that the pattern leaves open.
func (p *pathPattern) valueIn(target string) string {
	return strings.Trim(strings.TrimSuffix(strings.TrimPrefix(target, p.start), p.end), "/")
}

// folderReaders are functions that list the files of a folder, and those that list
// everything below it, for code that then loads what is there.
var folderReaders, treeReaders = []string{"readDir"}, []string{"listFilesRecursive", "import-tree", "haumea"}

// mentionsOf reads tokens, since most files that it sees turn out to say nothing.
func mentionsOf(source string, content []byte) pathMentions {
	var m pathMentions
	folder := filepath.ToSlash(filepath.Dir(source))
	tokens := slices.DeleteFunc(syntax.Lex(content), func(t syntax.Token) bool { return t.Kind == syntax.TokenComment })
	word := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(content[tokens[i].Start:tokens[i].End])
	}
	is := func(i int, kind syntax.TokenKind) bool { return i < len(tokens) && tokens[i].Kind == kind }
	for i, t := range tokens {
		switch t.Kind {
		case syntax.TokenIdent, syntax.TokenStringText:
			text := word(i)
			m.reads = m.reads || slices.Contains(folderReaders, text)
			m.walks = m.walks || slices.Contains(treeReaders, text)
			if t.Kind == syntax.TokenStringText && (strings.HasSuffix(text, ".nix") || strings.Contains(strings.Trim(text, "/"), "/")) && !strings.ContainsAny(text, " \n") {
				m.texts = append(m.texts, text)
			}
		case syntax.TokenStringOpen:
			if i > 1 && word(i-1) == "+" && tokens[i-2].Kind == syntax.TokenPath {
				continue // it goes with the literal
			}
			built, whole := builtBy(tokens[i:], content)
			built.at = t.Start
			if spellsFile(word, i, built, whole) {
				m.built = append(m.built, built)
			}
		case syntax.TokenPath:
			literal := word(i)
			if strings.ContainsAny(literal, "<:~") {
				continue
			}
			to := literal
			if !path.IsAbs(to) {
				to = path.Join(folder, literal)
			}
			switch {
			case is(i+1, syntax.TokenInterpOpen) && tokens[i+1].Start == t.End:
				if strings.HasSuffix(literal, "/") {
					to += "/"
				}
				end, deep := afterValue(content[tokens[i+1].Start:])
				m.built = append(m.built, pathPattern{start: to, end: end, deep: deep, at: t.Start})
				continue
			case word(i+1) == "+" && is(i+2, syntax.TokenStringOpen):
				built, whole := builtBy(tokens[i+2:], content)
				if whole {
					built.end = path.Join(to, built.end)
				}
				built.start, built.at = to, tokens[i+2].Start
				m.built = append(m.built, built)
			case word(i+1) == "+":
				m.built = append(m.built, pathPattern{start: to, added: true, at: t.Start})
			}
			m.paths = append(m.paths, to)
		}
	}
	return m
}

// builtBy reads the string that tokens start with. whole says that its text is all there
// is after the first value.
func builtBy(tokens []syntax.Token, content []byte) (p pathPattern, whole bool) {
	var texts []string // with "" between two values
	values, depth := 0, 0
	for _, t := range tokens[1:] {
		switch t.Kind {
		case syntax.TokenInterpOpen:
			if depth++; depth == 1 {
				if len(texts) == values {
					texts = append(texts, "")
				}
				values++
			}
		case syntax.TokenInterpClose:
			depth--
		case syntax.TokenStringText:
			if depth == 0 {
				texts = append(texts, string(content[t.Start:t.End]))
			}
		case syntax.TokenStringClose:
			if depth > 0 {
				continue
			}
			if len(texts) == values {
				texts = append(texts, "")
			}
			p.end = texts[values]
			if values == 0 || values == 1 && texts[0] == "" {
				if strings.HasPrefix(p.end, "/") {
					p.end = path.Clean(p.end)
				} else {
					p.end = "" // only a part of a path
				}
				return p, true
			}
			for i, text := range texts[:values] {
				p.deep = p.deep || i > 0 && strings.Contains(text, "/")
				if last := strings.LastIndexByte(text, '/'); strings.HasPrefix(text, "/") && last > 0 {
					p.middle, p.deep = text[:last+1], false
				}
			}
			return p, false
		}
	}
	return p, false
}

// spellsFile reports whether the string at token i may be the path of a Nix file, or of a
// folder that is loaded.
func spellsFile(word func(int) string, i int, p pathPattern, whole bool) bool {
	if whole && (len(p.end) < 2 || strings.ContainsAny(p.end, " \n")) {
		return false
	}
	if strings.HasSuffix(p.end, ".nix") || !whole && word(i-1) == "+" {
		return true
	}
	if !strings.Contains(p.middle+p.end, "/") {
		return false // "${name}.${system}"
	}
	for at := i - 1; at >= 0 && at > i-16; at-- {
		switch w := word(at); w {
		case "import", "[":
			return true
		case ";", "=", "{", "}", ",", ":":
			return false
		default:
			if strings.HasSuffix(w, "callPackage") {
				return true
			}
		}
	}
	return false
}

// afterValue returns what is left of a path after the value that text starts with, or
// after the last value of the path. deep says that there is a slash between two of them.
func afterValue(text []byte) (end string, deep bool) {
	depth := 0
	for _, t := range syntax.Lex(text) {
		switch t.Kind {
		case syntax.TokenInterpOpen:
			depth++
		case syntax.TokenInterpClose:
			if depth--; depth > 0 {
				continue
			}
			rest := text[t.End:]
			end := bytes.IndexFunc(rest, func(r rune) bool {
				return !(r == '/' || r == '.' || r == '_' || r == '-' || r == '+' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z')
			})
			if end < 0 {
				end = len(rest)
			}
			if !bytes.HasPrefix(rest[end:], []byte("${")) {
				return string(rest[:end]), deep
			}
			deep = deep || bytes.IndexByte(rest[:end], '/') >= 0
		}
	}
	return "", deep
}

// listing says how code lists the folder that a file is in.
type listing int

const (
	notListed    listing = iota
	folderListed         // see folderReaders
	treeListed
)

// of returns how many paths lead to target, and whether code can reach it by a list of a
// folder. at has the places that put together a path that may lead there.
func (m *pathMentions) of(target string) (count int, listed listing, at []int) {
	target = filepath.ToSlash(target)
	folder, isDefault := path.Dir(target), path.Base(target) == "default.nix"
	among := filepath.ToSlash(listedIn(target))
	for _, to := range m.paths {
		if to == target || isDefault && to == folder {
			count++
		}
		if m.reads && to == among {
			listed = max(listed, folderListed)
		}
		if m.walks && (to == folder || strings.HasPrefix(folder, strings.TrimSuffix(to, "/")+"/")) {
			listed = treeListed
		}
	}
	for _, p := range m.built {
		if p.leadsTo(target, m.texts) || isDefault && p.leadsTo(folder, m.texts) {
			at = append(at, p.at)
		}
	}
	return count, listed, at
}

// valueAt returns the value with which the path that is put together at an offset leads
// to target.
func (m *pathMentions) valueAt(at int, target string) string {
	target = filepath.ToSlash(target)
	for _, p := range m.built {
		if p.at != at {
			continue
		}
		if path.Base(target) == "default.nix" && !p.leadsTo(target, nil) {
			target = path.Dir(target)
		}
		return p.valueIn(target)
	}
	return target
}

// files returns those of files, which are sorted, that a path in m may lead to.
func (m *pathMentions) files(files []string) (found []string) {
	add := func(to string) {
		if at, ok := slices.BinarySearch(files, filepath.FromSlash(to)); ok {
			found = append(found, files[at])
		}
	}
	below := func(folder string, may func(string) bool) {
		folder = filepath.FromSlash(folder)
		at, _ := slices.BinarySearch(files, folder)
		for ; at < len(files) && strings.HasPrefix(files[at], folder); at++ {
			if may(files[at]) {
				found = append(found, files[at])
			}
		}
	}
	for _, to := range m.paths {
		add(to)
		add(path.Join(to, "default.nix"))
		if m.reads {
			below(strings.TrimSuffix(to, "/")+"/", func(file string) bool { return filepath.ToSlash(listedIn(file)) == to })
		}
	}
	for _, p := range m.built {
		if p.start == "" {
			continue // it may lead to any file
		}
		below(p.start, func(file string) bool {
			file = filepath.ToSlash(file)
			return p.leadsTo(file, m.texts) || path.Base(file) == "default.nix" && p.leadsTo(path.Dir(file), m.texts)
		})
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// listedIn returns the folder whose list has the file target, or the folder that it
// stands for.
func listedIn(target string) string {
	folder := filepath.Dir(target)
	if filepath.Base(target) == "default.nix" {
		return filepath.Dir(folder)
	}
	return folder
}

// mentionNeed is what the words of a file must have for its text to say something about
// a target. See pathMentions.of.
type mentionNeed struct {
	target    symbols.Word
	around    []symbols.Word // the folders around target
	computing []symbols.Word // without one of these, only a path to target counts
}

func mentionNeedOf(target, root string) mentionNeed {
	n := mentionNeed{target: symbols.PathWord(filepath.ToSlash(target)), around: []symbols.Word{symbols.Dots}, computing: []symbols.Word{symbols.Computed}}
	for dir := filepath.Dir(target); dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		n.around = append(n.around, symbols.PathWord(filepath.ToSlash(dir)))
	}
	n.around = append(n.around, symbols.PathWord(filepath.ToSlash(root)))
	for _, name := range slices.Concat(folderReaders, treeReaders) {
		n.computing = append(n.computing, symbols.NameWord(name))
	}
	return n
}

func (n *mentionNeed) mayBeIn(words symbols.Words) bool {
	return words.Has(n.target) || slices.ContainsFunc(n.computing, words.Has) && slices.ContainsFunc(n.around, words.Has)
}

// call is a call of the function that a file is, with its arguments in order.
type call struct {
	arguments []syntax.Node
	// packaged says that callPackage adds what the first argument lacks.
	packaged bool
}

// callsOf returns the calls of target in a file that has count paths to it, which are among
// literals. It is not ok if one of them is used in another way.
func (t *tracer) callsOf(source, target string, count int, literals []syntax.Node) (calls []call, ok bool) {
	file := filepath.Clean(target)
	var at []syntax.Node
	for _, n := range literals {
		if ref, _ := imports.RefOf(n); leads(source, ref.Literal, target) {
			at = append(at, n)
		}
	}
	if len(at) != count {
		return nil, false // in a part that has a syntax error, or an absolute path
	}
	for _, n := range at {
		ref, _ := imports.RefOf(n)
		folder := filepath.Join(filepath.Dir(source), filepath.FromSlash(ref.Literal)) != file
		c, is, readable := callAt(t.names, t.tree, n, folder)
		if !readable {
			// load "name" ./a.nix, where the function load does more than to import it
			found, ok := t.follow(n, filepath.ToSlash(filepath.Join(filepath.Dir(source), filepath.FromSlash(ref.Literal))), nil, 0)
			if !ok {
				return nil, false
			}
			for _, l := range found {
				calls = append(calls, l.call)
			}
			continue
		}
		if is {
			calls = append(calls, c)
		}
	}
	return calls, true
}

// callAt returns the call that loads the path literal n. A folder also has other uses,
// such as the sources of a package. Then is is false.
func callAt(names *scopes.File, tree *syntax.Tree, n syntax.Node, folder bool) (c call, is, readable bool) {
	n = outOfParens(n)
	parent := n.Parent()
	if function, argument, ok := syntax.Application(parent); ok {
		if argument != n {
			return call{}, false, false
		}
		if packaged, ok := loader(names, function); ok {
			return call{argumentsAfter(parent), packaged}, true, true
		}
		if c, ok := wrapperOf(names, function); ok {
			c.arguments = append(c.arguments, argumentsAfter(parent)...)
			return c, true, true
		}
		return call{}, false, folder && takesSources(names, function)
	}
	if parent.Kind() == "list_expression" {
		// map fragment [ ./a.nix ./b.nix ]
		list := outOfParens(parent)
		mapped, argument, ok := syntax.Application(list.Parent())
		if !ok || argument != list {
			return call{}, false, false
		}
		mapper, function, ok := syntax.Application(syntax.Unwrap(mapped))
		if !ok || !isMap(names, mapper) {
			return call{}, false, false
		}
		if packaged, ok := loader(names, function); ok {
			return call{nil, packaged}, true, true
		}
		c, ok := wrapperOf(names, function)
		return c, ok, ok
	}
	return call{}, false, folder && !loadedByName(names, tree, n)
}

func outOfParens(n syntax.Node) syntax.Node {
	for n.Parent().Kind() == "parenthesized_expression" {
		n = n.Parent()
	}
	return n
}

// argumentsAfter returns the arguments that the value of n is applied to, in order.
func argumentsAfter(n syntax.Node) (arguments []syntax.Node) {
	for {
		n = outOfParens(n)
		function, argument, ok := syntax.Application(n.Parent())
		if !ok || function != n {
			return arguments
		}
		arguments = append(arguments, argument)
		n = n.Parent()
	}
}

// loader reports whether function is import or callPackage.
func loader(names *scopes.File, function syntax.Node) (packaged, ok bool) {
	switch o := names.Origin(function); o.Kind {
	case scopes.OriginGlobal:
		return false, o.Name == "import"
	case scopes.OriginPackages:
		return true, len(o.Rest) > 0 && o.Rest[len(o.Rest)-1] == "callPackage"
	case scopes.OriginUnknown:
		// A package set that the file gets from outside, as in `final.callPackage`.
		return true, strings.HasSuffix(syntax.Unwrap(function).Text(), ".callPackage")
	}
	return false, false
}

// wrapperOf reads a function such as `file: import file { inherit cfg; }`.
func wrapperOf(names *scopes.File, function syntax.Node) (call, bool) {
	function = syntax.Unwrap(localValue(names, syntax.Unwrap(function)))
	parameter := function.ChildByFieldName("universal")
	if function.Kind() != "function_expression" || parameter.IsZero() || !function.ChildByFieldName("formals").IsZero() {
		return call{}, false
	}
	var arguments []syntax.Node
	n := syntax.Unwrap(function.ChildByFieldName("body"))
	for {
		inner, argument, ok := syntax.Application(n)
		if !ok {
			return call{}, false
		}
		if packaged, ok := loader(names, inner); ok {
			argument = syntax.Unwrap(argument)
			ref := names.ReferenceAt(argument.Range().Start)
			if argument.Kind() != "variable_expression" || ref == nil || ref.Target == nil ||
				ref.Target.Kind != scopes.Param || ref.Target.DefScope.Range != function.Range() {
				return call{}, false
			}
			slices.Reverse(arguments)
			return call{arguments, packaged}, true
		}
		arguments = append(arguments, argument)
		n = syntax.Unwrap(inner)
	}
}

func isMap(names *scopes.File, function syntax.Node) bool { return isFunction(names, function, "map") }

// isFunction reports whether function is the one called name of builtins or lib.
func isFunction(names *scopes.File, function syntax.Node, name string) bool {
	if o := names.Origin(function); o.Kind == scopes.OriginGlobal {
		return o.Name == name
	}
	path, ok := names.LibPath(function)
	return ok && len(path) > 0 && path[len(path)-1] == name
}

// sourceFunctions read a file or a folder, or its name, and do not load it.
var sourceFunctions = []string{
	"baseNameOf", "cleanSource", "cleanSourceWith", "dirOf", "fileContents", "filterSource", "hashFile", "importJSON", "importTOML",
	"path", "pathExists", "pathIsDirectory", "pathIsRegularFile", "readDir", "readFile", "readFileType", "sourceByRegex",
	"sourceFilesBySuffices", "storePath", "toString",
}

// takesSources reports whether a function uses a path for what is there, and does not
// load it.
func takesSources(names *scopes.File, function syntax.Node) bool {
	for { // filterSource test ./folder
		inner, _, ok := syntax.Application(syntax.Unwrap(function))
		if !ok {
			break
		}
		function = inner
	}
	if o := names.Origin(function); o.Kind == scopes.OriginGlobal {
		return slices.Contains(sourceFunctions, o.Name)
	}
	if path, ok := names.LibPath(function); ok && len(path) > 0 {
		return slices.Contains(sourceFunctions, path[len(path)-1]) || slices.Contains(path, "fileset") || slices.Contains(path, "sources")
	}
	text := syntax.Unwrap(function).Text()
	name := strings.ToLower(text[strings.LastIndexByte(text, '.')+1:])
	return strings.Contains(name, "source") || strings.Contains(name, "src") || name == "filter" // that of a source
}

// readAsText reports whether the path that n is a part of goes straight to a
// function that takes sources.
func readAsText(names *scopes.File, n syntax.Node) bool {
	for {
		n = outOfParens(n)
		parent := n.Parent()
		if function, argument, ok := syntax.Application(parent); ok {
			return argument == n && takesSources(names, function)
		}
		switch parent.Kind() {
		case "binary_expression":
			if operator := parent.ChildByFieldName("operator").Text(); operator != "+" && operator != "++" {
				return false
			}
		case "list_expression":
		case "function_expression":
			// lib.fileset.unions (map (name: ./dir + "/${name}") names)
			f := outOfParens(parent)
			mapper, argument, ok := syntax.Application(f.Parent())
			mapped := outOfParens(f.Parent())
			if whole, _, applied := syntax.Application(mapped.Parent()); !ok || argument != f || !isMap(names, mapper) || !applied || whole != mapped {
				return false
			}
			parent = mapped.Parent()
		default:
			return false
		}
		n = parent
	}
}

// loadedByName reports whether the file gives a name to the path n and then loads that
// name, gives it to a function that may do so, or puts it in a list.
func loadedByName(names *scopes.File, tree *syntax.Tree, n syntax.Node) bool {
	_, uses := names.NamedUses(tree, n)
	return slices.ContainsFunc(uses, func(use syntax.Node) bool {
		use = outOfParens(use)
		function, argument, ok := syntax.Application(use.Parent())
		return ok && argument == use && !takesSources(names, function) || use.Parent().Kind() == "list_expression"
	})
}
