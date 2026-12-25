// Package libdoc documents the functions of nixpkgs' lib and the attributes that
// common package builders take.
//
// index.txt lists every path below lib with its kind and where its record is in
// docs.bin, which holds one compressed record per definition. Both stay in the
// binary's read-only data, and a question decodes one record. gen.go writes them
// from the doc comments of nixpkgs, whose licence is in LICENSE.nixpkgs.
package libdoc

import (
	"compress/flate"
	_ "embed"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/signature"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

//go:generate go run gen.go /path/to/nixpkgs

//go:embed index.txt
var index string

// License is the license of nixpkgs.
//
//go:embed LICENSE.nixpkgs
var License string

//go:embed docs.bin
var docs string

// Kind says what a name in lib is.
type Kind byte

const (
	Function Kind = 'f'
	Set      Kind = 's'
	Value    Kind = 'v'
	// Builtin is another name for a Nix builtin.
	Builtin Kind = 'b'
)

// Entry is one name in lib.
type Entry struct {
	Kind Kind
	// Name is the shortest path to the definition, such as `lib.join` for
	// lib.strings.join. It is empty when nothing more is known about the entry.
	Name string
	// Builtin is the name of the builtin when Kind is Builtin.
	Builtin string
	// Fallback is set when lib has its own version for a Nix without the builtin.
	Fallback bool
	// Type and Doc, which is Markdown, may be empty.
	Type, Doc string
	// Signature is set when Kind is Function.
	Signature *signature.Function
}

// Name is a completion.
type Name struct {
	Name string
	Kind Kind
	// Builtin and Fallback are those of the Entry.
	Builtin  string
	Fallback bool
}

// Lookup returns the entry at path below lib.
func Lookup(path []string) (Entry, bool) {
	name := strings.Join(path, ".")
	line, ok := find(name)
	if !ok {
		r, ok := flakeOnly[name]
		if !ok {
			return Entry{}, false
		}
		return Entry{Kind: Function, Name: r.Name, Type: r.Type, Doc: r.Doc, Signature: r.function()}, true
	}
	fields := strings.Fields(line)
	e := Entry{Kind: Kind(fields[1][0])}
	if e.Kind == Builtin {
		e.Builtin, e.Fallback = fields[2], len(fields) > 3
		return e, true
	}
	if len(fields) < 4 {
		e.Doc = extraDocs[name]
		return e, true
	}
	start, _ := strconv.Atoi(fields[2])
	length, _ := strconv.Atoi(fields[3])
	r, ok := decode(docs[start : start+length])
	if !ok {
		return Entry{}, false
	}
	e.Name, e.Type, e.Doc = r.Name, r.Type, r.Doc
	if e.Kind == Function {
		if e.Signature = r.function(); e.Signature == nil {
			return Entry{}, false
		}
	}
	return e, true
}

// Has reports whether there is an entry at path below lib. Unlike Lookup it does
// not decompress the documentation.
func Has(path []string) bool {
	_, ok := find(strings.Join(path, "."))
	return ok
}

// Lib returns the function at path below lib, or nil. Builtins are not included.
func Lib(path []string) *signature.Function {
	e, _ := Lookup(path)
	return e.Signature
}

// Complete returns the names below path that start with prefix, in order. An empty
// path stands for lib itself.
func Complete(path []string, prefix string) []Name {
	base := strings.Join(append(append([]string{}, path...), ""), ".")
	var names []Name
	for rest := index[search(base+prefix):]; rest != "" && strings.HasPrefix(rest, base+prefix); {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		name, about, _ := strings.Cut(line[len(base):], " ")
		if strings.Contains(name, ".") {
			continue
		}
		n := Name{Name: name, Kind: Kind(about[0])}
		if n.Kind == Builtin {
			n.Builtin, about, _ = strings.Cut(about[2:], " ")
			n.Fallback = about != ""
		}
		names = append(names, n)
	}
	return names
}

// find returns the line of the index for a path.
func find(path string) (string, bool) {
	rest := index[search(path+" "):]
	line, _, _ := strings.Cut(rest, "\n")
	return line, path != "" && strings.HasPrefix(line, path+" ")
}

// search returns the offset of the first line that is not less than text.
func search(text string) int {
	lineStart := func(at int) int { return strings.LastIndexByte(index[:at], '\n') + 1 }
	at := sort.Search(len(index), func(i int) bool { return index[lineStart(i):] >= text })
	return lineStart(at)
}

// Record is what docs.bin holds for a definition.
type Record struct {
	Name string
	// Head is the start of the function up to its last `:`, as Nix source.
	Head, Type, Doc string
}

const separator = "\x00"

// Encode returns the text of r before compression.
func (r Record) Encode() string {
	return strings.Join([]string{r.Name, r.Head, r.Type, r.Doc}, separator)
}

func decode(data string) (Record, bool) {
	text, err := io.ReadAll(flate.NewReaderDict(strings.NewReader(data), Dictionary()))
	fields := strings.Split(string(text), separator)
	if err != nil || len(fields) != 4 {
		return Record{}, false
	}
	return Record{fields[0], fields[1], fields[2], fields[3]}, true
}

func (r Record) function() *signature.Function {
	tree, err := syntax.Parse([]byte(r.Head + " null"))
	if err != nil {
		return nil
	}
	f := signature.FromNode(tree.Body())
	if f != nil {
		f.Name = r.Name
		f.SetDoc(r.Doc)
		f.Type = r.Type
	}
	return f
}

// Dictionary holds text that many records share. Changing it means running gen.go
// again.
func Dictionary() []byte { return []byte(dictionary) }

const dictionary = "structured function argument\n\n: The attribute set\n\n: The default value\n\n# Output\n\n" +
	"lib.modules.lib.types.lib.options.lib.fileset.lib.customisation.lib.generators.lib.fixedPoints.lib.meta.lib.path.lib.trivial.lib.attrsets.lib.lists.lib.strings." +
	"-> String -> AttrSet -> Bool -> Int -> Any -> Derivation -> Path :: [ a ] -> [a] -> { ... }\x00" +
	"config options default description name value list f x y: pred: attrs: string: true false null throw " +
	"This function returns the given value if the argument is an attribute set. " +
	"\n\n# Inputs\n\n`f`\n\n: Function to apply\n\n`list`\n\n: Input list\n\n`attrs`\n\n: 1\\. Function argument\n\n`s`\n\n: Input string" +
	"\n\n# Examples\n\n## `lib.strings.` usage example\n\n```nix\n => true\n => false\n => [ \"a\" \"b\" ]\n => { a = 1; b = 2; }\n```"
