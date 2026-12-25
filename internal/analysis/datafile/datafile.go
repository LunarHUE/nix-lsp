// Package datafile reads JSON and TOML files the way Nix does and remembers where each
// key is. A file that Nix might read in another way is an error, and a value that Nix
// might show in another way has no spelling.
package datafile

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
)

// Format is how a file is written.
type Format int

const (
	JSON Format = iota
	TOML
)

// Kind is the type of a value in Nix.
type Kind int

const (
	// Unknown is a value that Nix may read or show in another way.
	Unknown Kind = iota
	Set
	List
	String
	Int
	Float
	Bool
	Null
)

// Value is one value of a file.
type Value struct {
	Kind Kind
	// Text is the content of a string, or a number, boolean or null as Nix spells it.
	Text string
	// Keys are those of a set in the order of the file.
	Keys []Key
	// Items are those of a list.
	Items []*Value

	names map[string]int // of Keys, once there are many
	state tableState     // of a TOML table
}

// Key is a name in a set.
type Key struct {
	Name       string
	Value      *Value
	start, end int // of the name in the file, without quotes
}

// File is a file that Nix can read.
type File struct {
	Root *Value
	// Complete reports that nothing in the file makes Nix refuse it.
	Complete bool
	// Secret reports that the file says itself that it is encrypted.
	Secret bool
	// Size is about how many bytes of memory the file takes.
	Size int

	index *textpos.Index
}

// maxDepth bounds the sets and lists inside each other.
const maxDepth = 256

var (
	errSyntax    = errors.New("syntax error")
	errDuplicate = errors.New("duplicate key")
	errDepth     = errors.New("too deep")
	errNumber    = errors.New("number out of range")
)

// Parse reads content.
func Parse(format Format, content []byte) (*File, error) {
	// Nix skips the mark, and an editor does not count it as a character.
	content = bytes.TrimPrefix(content, []byte("\ufeff"))
	if !utf8.Valid(content) {
		return nil, fmt.Errorf("%w: not UTF-8", errSyntax)
	}
	f := &File{}
	var err error
	if format == TOML {
		p := tomlParser{text: string(content), complete: true}
		f.Root, err = p.parse()
		f.Complete = p.complete
	} else {
		p := jsonParser{text: string(content), complete: true}
		f.Root, err = p.parse()
		f.Complete = p.complete
	}
	if err != nil {
		return nil, err
	}
	f.Secret = f.Root.Get("sops") != nil
	f.index = textpos.NewIndex(content)
	f.Size = len(content) + f.Root.size()
	return f, nil
}

// size returns about how many bytes v takes without its text.
func (v *Value) size() int {
	size := int(unsafe.Sizeof(*v)) + cap(v.Keys)*int(unsafe.Sizeof(Key{})) + cap(v.Items)*int(unsafe.Sizeof(v)) + len(v.names)*mapEntry
	for _, key := range v.Keys {
		size += key.Value.size()
	}
	for _, item := range v.Items {
		size += item.size()
	}
	return size
}

// mapEntry is about how many bytes a name in a map takes.
const mapEntry = 48

// Range returns where the name of k is.
func (f *File) Range(k *Key) textpos.Range {
	return textpos.Range{Start: f.index.PositionAt(k.start), End: f.index.PositionAt(k.end)}
}

// Found is where a path of names ends.
type Found struct {
	// Key is the last one that exists, or nil if there is none.
	Key *Key
	// Value is what it leads to, or the whole file.
	Value *Value
	// Missing are the names that Value does not have, from the first one on.
	Missing []string
}

// Find follows path as far as it goes.
func (f *File) Find(path []string) Found {
	found := Found{Value: f.Root}
	for i, name := range path {
		key := found.Value.Get(name)
		if key == nil {
			found.Missing = path[i:]
			break
		}
		found.Key, found.Value = key, key.Value
	}
	return found
}

// manyKeys is how many keys a set needs before it is worth a map.
const manyKeys = 16

// Get returns the key called name, or nil.
func (v *Value) Get(name string) *Key {
	if v.names != nil {
		if i, ok := v.names[name]; ok {
			return &v.Keys[i]
		}
		return nil
	}
	for i := range v.Keys {
		if v.Keys[i].Name == name {
			return &v.Keys[i]
		}
	}
	return nil
}

// add adds a key that is not in the set yet.
func (v *Value) add(k Key) {
	v.Keys = append(v.Keys, k)
	if v.names == nil && len(v.Keys) >= manyKeys {
		v.names = make(map[string]int, 2*len(v.Keys))
		for i, k := range v.Keys {
			v.names[k.Name] = i
		}
	} else if v.names != nil {
		v.names[k.Name] = len(v.Keys) - 1
	}
}

// intValue returns the value of an integer without leading zeros.
func intValue(text string) *Value {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return &Value{} // JSON makes another number of it
	}
	return &Value{Kind: Int, Text: strconv.FormatInt(n, 10)}
}

func floatValue(text string) (*Value, error) {
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, errNumber
	}
	format := byte('g')
	if size := math.Abs(n); size == 0 || size >= 1e-5 && size < 1e16 {
		format = 'f'
	}
	if text = strconv.FormatFloat(n, format, -1, 64); !strings.ContainsAny(text, ".e") {
		text += ".0" // tells it from an integer
	}
	return &Value{Kind: Float, Text: text}, nil
}

// The lengths of strings and sets in Short and Long.
const (
	shortText  = 60
	longText   = 200
	shortNames = 4
	longNames  = 10
)

// Short returns v on one line, or "" if its spelling is not certain.
func (v *Value) Short() string {
	switch v.Kind {
	case Unknown:
		return ""
	case String:
		return quoted(v.Text, shortText)
	case List:
		switch len(v.Items) {
		case 0:
			return "[ ]"
		case 1:
			return "[ 1 item ]"
		}
		return fmt.Sprintf("[ %d items ]", len(v.Items))
	case Set:
		if len(v.Keys) == 0 {
			return "{ }"
		}
		var names []string
		for _, k := range v.Keys[:min(len(v.Keys), shortNames)] {
			names = append(names, attr(k.Name))
		}
		more := ""
		if len(v.Keys) > shortNames {
			more = fmt.Sprintf(", … %d names", len(v.Keys))
		}
		return "{ " + strings.Join(names, ", ") + more + " }"
	}
	return v.Text
}

// Long is Short with more of a string and the values of a set.
func (v *Value) Long() string {
	switch {
	case v.Kind == String:
		return quoted(v.Text, longText)
	case v.Kind != Set || len(v.Keys) == 0:
		return v.Short()
	}
	var b strings.Builder
	b.WriteString("{\n")
	for _, k := range v.Keys[:min(len(v.Keys), longNames)] {
		short := k.Value.Short()
		if short == "" {
			short = "…"
		}
		fmt.Fprintf(&b, "  %s = %s;\n", attr(k.Name), short)
	}
	if more := len(v.Keys) - longNames; more > 0 {
		fmt.Fprintf(&b, "  # %d more\n", more)
	}
	b.WriteString("}")
	return b.String()
}

// attr spells the name of an attribute.
func attr(name string) string {
	if syntax.IsPlainAttr(name) && len(name) <= shortText {
		return name
	}
	return quoted(name, shortText)
}

// quoted returns a string literal with at most limit characters of s.
func quoted(s string, limit int) string {
	count := 0
	for i := range s {
		if count == limit {
			return `"` + syntax.EscapeString(s[:i]) + `…"`
		}
		count++
	}
	return syntax.QuoteString(s)
}
