// Package options parses the official NixOS options.json artifact into a
// segment trie and renders per-option documentation for hover. Like the rest of
// the analysis code it is a pure function of its inputs: it performs no I/O,
// no network access, and no nix execution. Data acquisition (download, brotli
// decompression, caching) is the responsibility of a separate slice.
package options

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset/table"
)

// Doc is the documentation for one option, rendered ready for display. Default
// and Example hold Nix source text (empty when the field was absent); the
// matching IsMD flag is true when the value originated from a literalMD block
// and should be rendered as prose rather than a nix code fence.
//
// The JSON form is what an Index stores per option; Loc and Type are stored apart.
type Doc struct {
	Loc         []string `json:"-"` // path segments as declared, placeholders such as "<name>" and "*" kept
	Type        string   `json:"-"`
	Description string   `json:",omitempty"`
	Default     string   `json:",omitempty"` // Nix source text, "" if absent
	DefaultIsMD bool     `json:",omitempty"` // true when default came from a literalMD (render as prose, not code)
	// DefaultUnknown says that Default is empty because the source does not tell, not
	// because there is none.
	DefaultUnknown bool     `json:",omitempty"`
	Example        string   `json:",omitempty"`
	ExampleIsMD    bool     `json:",omitempty"`
	Declarations   []string `json:",omitempty"`
	ReadOnly       bool     `json:",omitempty"`
}

// FormatVersion is the version of the bytes that Bytes returns. Bump it when the
// JSON form of Doc or the table encoding changes.
const FormatVersion = 1

// Index is a lookup structure over parsed options. The options sit in a table
// whose nodes form a tree by path segment; names, types and tree walks need no
// decoding, and the other fields of a Doc are decompressed when it is looked up.
type Index struct {
	table *table.Table
	*overlay
}

func isPlaceholder(seg string) bool {
	return seg == "*" || strings.HasPrefix(seg, "<") && strings.HasSuffix(seg, ">")
}

// rawEntry mirrors the on-disk shape of a single options.json value. Fields
// whose interpretation varies (default, example, declarations) are decoded
// lazily so that malformed or unusual shapes can be tolerated per field.
type rawEntry struct {
	Description  string            `json:"description"`
	Type         string            `json:"type"`
	Default      json.RawMessage   `json:"default"`
	Example      json.RawMessage   `json:"example"`
	Declarations []json.RawMessage `json:"declarations"`
	Loc          []string          `json:"loc"`
	ReadOnly     bool              `json:"readOnly"`
}

// Parse decodes the official options.json (a JSON object keyed by dotted path),
// one entry at a time, into an Index. Unknown fields are ignored, a field of an
// unexpected type is left empty, and an entry that is not an object is skipped.
// It returns an error when r does not hold exactly one JSON object.
func Parse(r io.Reader) (*Index, error) {
	dec := json.NewDecoder(r)
	var b table.Builder
	err := table.Members(dec, func(key string) error {
		var e rawEntry
		if ok, err := table.Entry(dec, &e); !ok {
			return err
		}
		loc := e.Loc
		if len(loc) == 0 {
			loc = strings.Split(key, ".")
		}
		if strings.HasPrefix(loc[0], "<imports") {
			// Options of a modular service, listed under the import that provides
			// them ("<imports = [ pkgs.php.services.default ]>"). No attribute path
			// in a file leads there.
			return nil
		}

		doc := Doc{
			Description:  e.Description,
			Declarations: parseDeclarations(e.Declarations),
			ReadOnly:     e.ReadOnly,
		}
		doc.Default, doc.DefaultIsMD = renderRawValue(e.Default)
		doc.Example, doc.ExampleIsMD = renderRawValue(e.Example)
		return add(&b, loc, e.Type, doc)
	})
	if err == nil {
		err = table.End(dec)
	}
	if err != nil {
		return nil, err
	}
	return &Index{table: b.Build()}, nil
}

// New returns an Index of docs. A later one replaces an earlier one with the same Loc.
func New(docs []Doc) *Index {
	var b table.Builder
	for _, doc := range docs {
		// A Doc has nothing that JSON cannot hold.
		_ = add(&b, doc.Loc, doc.Type, doc)
	}
	return &Index{table: b.Build()}
}

func add(b *table.Builder, loc []string, typ string, doc Doc) error {
	body, err := json.Marshal(doc)
	if err == nil {
		b.Add(loc, typ, body)
	}
	return err
}

// Open restores an Index from what Bytes returned and keeps data.
func Open(data []byte) (*Index, error) {
	t, err := table.Open(data)
	if err != nil {
		return nil, err
	}
	return &Index{table: t}, nil
}

// Bytes returns the encoded index, which the caller must not change. It is not for an
// Index from With.
func (ix *Index) Bytes() []byte { return ix.table.Bytes() }

// Len reports the number of options held in the index.
func (ix *Index) Len() int {
	if ix == nil {
		return 0
	}
	if ix.overlay != nil {
		return ix.table.Len() - ix.hidden + ix.over.Len()
	}
	return ix.table.Len()
}

// Lookup resolves an attribute path to its Doc. At each level it tries an exact
// child, then the wildcard children, backtracking when a branch dead-ends. It
// succeeds only when the final node holds a Doc, so an option group (interior node) reports
// found=false.
func (ix *Index) Lookup(path []string) (*Doc, bool) {
	t, rec, ok := ix.record(path)
	if !ok {
		return nil, false
	}
	doc := &Doc{Loc: t.Path(rec), Type: t.Label(rec)}
	// The table's checksum covers the body, so this is what Parse wrote.
	_ = json.Unmarshal(t.Body(rec), doc)
	return doc, true
}

// Type resolves an attribute path like Lookup and returns only the option's type,
// which needs no decompression.
func (ix *Index) Type(path []string) (string, bool) {
	t, rec, ok := ix.record(path)
	if !ok {
		return "", false
	}
	return t.Label(rec), true
}

// record returns the number of an option in the table that has it.
func (ix *Index) record(path []string) (*table.Table, int, bool) {
	if ix == nil {
		return nil, 0, false
	}
	if ix.overlay != nil {
		if t, rec, ok := ix.over.record(path); ok {
			return t, rec, true
		}
	}
	n, ok := find(ix.table.Root(), path, func(n table.Node) bool {
		_, ok := ix.option(n)
		return ok
	})
	if !ok {
		return nil, 0, false
	}
	rec, ok := n.Record()
	return ix.table, rec, ok
}

// LookupNearest resolves an attribute path to its Doc, falling back to the
// longest strict prefix that is a documented option when the full path misses.
// This serves hovers on wildcard instance segments: [systemd services demo-web]
// matches into the trie but the <name> node holds no doc, so the fallback finds
// the systemd.services attrsOf doc instead. matched is the (sub)path that
// actually resolved, so a renderer can honestly name what is documented. It
// reports ok=false when no prefix (length >= 1) resolves.
func (ix *Index) LookupNearest(path []string) (*Doc, []string, bool) {
	for end := len(path); end >= 1; end-- {
		if doc, ok := ix.Lookup(path[:end]); ok {
			return doc, path[:end], true
		}
	}
	return nil, nil, false
}

// Child describes one completable child segment of an option group: one entry a
// dot-triggered completion offers under a resolved option path.
type Child struct {
	Name        string // concrete segment name ("firewall", "enable")
	IsOption    bool   // true when this child is itself a documented option (leaf)
	Type        string // the option's type, "" for a group
	HasChildren bool   // true when deeper segments exist under it
}

// Children lists the completable child segments of the option group reached by
// descending path with the same wildcard tolerance as Lookup. An empty path
// returns the top-level groups. The children are sorted by Name; a placeholder is
// never listed, since it is not a name to insert. It returns nil when path does not reach a node or the
// reached node has no concrete children. nil-receiver safe.
func (ix *Index) Children(path []string) []Child {
	if ix == nil {
		return nil
	}
	var out []Child
	if n, ok := find(ix.table.Root(), path, ix.alive); ok {
		for name, node := range n.Children("") {
			if isPlaceholder(name) || !ix.alive(node) {
				continue
			}
			child := Child{Name: name, HasChildren: ix.aliveBelow(node)}
			if rec, ok := ix.option(node); ok {
				child.IsOption, child.Type = true, ix.table.Label(rec)
			}
			out = append(out, child)
		}
	}
	if ix.overlay != nil {
		out = mergeChildren(out, ix.over.Children(path))
	}
	return out
}

// find returns the first node at the end of path that accept allows.
func find(n table.Node, path []string, accept func(table.Node) bool) (table.Node, bool) {
	if len(path) == 0 {
		return n, accept(n)
	}
	if child, ok := n.Child(path[0]); ok {
		if found, ok := find(child, path[1:], accept); ok {
			return found, true
		}
	}
	for _, w := range wildcards(n) {
		if found, ok := find(w, path[1:], accept); ok {
			return found, true
		}
	}
	return table.Node{}, false
}

// wildcards returns the children that stand for any instance name, in matching
// order: attribute set placeholders ("<name>", "<config-name>") in descending
// order, then the list element "*".
func wildcards(n table.Node) []table.Node {
	var out []table.Node
	for name, child := range n.Children("<") {
		if isPlaceholder(name) {
			out = append(out, child)
		}
	}
	slices.Reverse(out)
	if child, ok := n.Child("*"); ok {
		out = append(out, child)
	}
	return out
}

// renderRawValue turns a raw default/example value into display text and a flag
// marking markdown prose. A literalExpression yields its text verbatim; a
// literalMD yields its text with isMD=true; any other value (a plain JSON
// scalar, list, or object from older datasets) is rendered as compact JSON. An
// absent value yields "".
func renderRawValue(raw json.RawMessage) (text string, isMD bool) {
	if len(raw) == 0 {
		return "", false
	}
	var lit struct {
		Type string `json:"_type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &lit); err == nil {
		switch lit.Type {
		case "literalExpression":
			return lit.Text, false
		case "literalMD":
			return lit.Text, true
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw), false
	}
	return buf.String(), false
}

// parseDeclarations normalizes the declarations array to plain strings. String
// entries are kept as-is; object entries contribute their "name", falling back
// to "url"; anything else is skipped.
func parseDeclarations(raw []json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	for _, r := range raw {
		var s string
		if err := json.Unmarshal(r, &s); err == nil {
			out = append(out, s)
			continue
		}
		var obj struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if err := json.Unmarshal(r, &obj); err != nil {
			continue
		}
		switch {
		case obj.Name != "":
			out = append(out, obj.Name)
		case obj.URL != "":
			out = append(out, obj.URL)
		}
	}
	return out
}
