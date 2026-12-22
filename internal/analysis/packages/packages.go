// Package packages parses the official NixOS channel packages.json artifact into
// an attr-keyed index and renders per-package documentation for hover. Like the
// rest of the analysis code it is a pure function of its inputs: it performs no
// network access and no nix execution, reading only from the io.Reader it is
// handed. The artifact is enormous (hundreds of MB decompressed), so ParseStream
// reads one entry at a time and keeps only the few fields hover shows.
package packages

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset/table"
)

// Doc is the documentation for one package, reduced to the few fields hover
// shows. Attr is the attribute-path key it was found under; the remaining fields
// come from the artifact entry and may each be empty.
//
// The JSON form is what an Index stores per package; Attr and Version are stored
// apart.
type Doc struct {
	Attr        string `json:"-"`
	Version     string `json:"-"`
	Pname       string `json:"p,omitempty"`
	Description string `json:"d,omitempty"`
	Homepage    string `json:"h,omitempty"`
}

// FormatVersion is the version of the bytes that Bytes returns. Bump it when the
// JSON form of Doc, the table encoding or the command list changes.
const FormatVersion = 2

// Index is a lookup over parsed packages by attribute path. Names and versions
// are readable at once; the other fields of a Doc are decompressed when it is
// looked up.
type Index struct {
	table *table.Table
	// commands is the text Commands searches, and data the table and that text as
	// one piece.
	commands []byte
	data     []byte
}

// SplitAttr splits a dotted attribute path into its names. A quoted name, as in
// rubyPackages."http_parser.rb", is one segment without its quotes.
func SplitAttr(attr string) []string {
	if !strings.Contains(attr, `"`) {
		return strings.Split(attr, ".")
	}
	var segs []string
	var seg strings.Builder
	quoted := false
	for i := 0; i < len(attr); i++ {
		switch c := attr[i]; {
		case c == '"':
			quoted = !quoted
		case c == '\\' && quoted && i+1 < len(attr):
			i++
			seg.WriteByte(attr[i])
		case c == '.' && !quoted:
			segs = append(segs, seg.String())
			seg.Reset()
		default:
			seg.WriteByte(c)
		}
	}
	return append(segs, seg.String())
}

var bareName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_'-]*$`)

// JoinAttr is the inverse of SplitAttr: it quotes the names that need it, as the
// artifact does.
func JoinAttr(path []string) string {
	names := make([]string, len(path))
	for i, name := range path {
		if !bareName.MatchString(name) {
			name = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`
		}
		names[i] = name
	}
	return strings.Join(names, ".")
}

// rawPackage mirrors the on-disk shape of a single packages.json entry, decoding
// only the handful of fields hover needs. Homepage is kept raw because the data
// encodes it as either a string or a list of strings.
type rawPackage struct {
	Pname   string `json:"pname"`
	Version string `json:"version"`
	Meta    struct {
		Description string          `json:"description"`
		Homepage    json.RawMessage `json:"homepage"`
		MainProgram string          `json:"mainProgram"`
	} `json:"meta"`
}

// ParseStream decodes the official packages.json artifact from r into an Index.
// A field of an unexpected type is left empty, and an entry that is not an object
// is skipped. It returns an error when r does not hold exactly one JSON object.
func ParseStream(r io.Reader) (*Index, error) {
	dec := json.NewDecoder(r)
	var b table.Builder
	commands := make(commandList)
	err := table.Members(dec, func(key string) error {
		if key != "packages" {
			var ignored json.RawMessage
			return dec.Decode(&ignored)
		}
		return table.Members(dec, func(attr string) error {
			var e rawPackage
			if ok, err := table.Entry(dec, &e); !ok {
				return err
			}
			commands.add(attr, e.Meta.MainProgram)
			return add(&b, Doc{
				Attr:        attr,
				Pname:       e.Pname,
				Version:     e.Version,
				Description: e.Meta.Description,
				Homepage:    firstHomepage(e.Meta.Homepage),
			})
		})
	})
	if err == nil {
		err = table.End(dec)
	}
	if err != nil {
		return nil, fmt.Errorf("packages: %w", err)
	}
	return newIndex(b.Build(), commands), nil
}

func add(b *table.Builder, doc Doc) error {
	body, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	b.Add(SplitAttr(doc.Attr), doc.Version, body)
	return nil
}

// Bytes returns the encoded index, which the caller must not change.
func (ix *Index) Bytes() []byte { return ix.data }

// firstHomepage normalizes the raw homepage value, which the data encodes as
// either a string or a list of strings. It returns the string, the first
// non-empty list element, or "" when absent or an unexpected shape.
func firstHomepage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, v := range list {
			if v != "" {
				return v
			}
		}
	}
	return ""
}

// Lookup resolves an attribute path to its Doc.
func (ix *Index) Lookup(path []string) (*Doc, bool) {
	n, ok := ix.node(path)
	if !ok {
		return nil, false
	}
	rec, ok := n.Record()
	if !ok {
		return nil, false
	}
	doc := &Doc{Attr: JoinAttr(path), Version: ix.table.Label(rec)}
	// The table's checksum covers the body, so this is what ParseStream wrote.
	_ = json.Unmarshal(ix.table.Body(rec), doc)
	return doc, true
}

func (ix *Index) node(path []string) (table.Node, bool) {
	if ix == nil {
		return table.Node{}, false
	}
	n, ok := ix.table.Root(), true
	for _, name := range path {
		if n, ok = n.Child(name); !ok {
			break
		}
	}
	return n, ok
}

// Child is one name directly below an attribute path.
type Child struct {
	Name      string
	IsPackage bool // false when the name only groups packages
	Version   string
}

// Children lists the names below ns that start with prefix, sorted and at most
// limit of them; more reports that others were left out. A large package set
// costs no more than a single package.
func (ix *Index) Children(ns []string, prefix string, limit int) (children []Child, more bool) {
	n, ok := ix.node(ns)
	if !ok {
		return nil, false
	}
	for name, node := range n.Children(prefix) {
		if len(children) == limit {
			return children, true
		}
		child := Child{Name: name}
		if rec, ok := node.Record(); ok {
			child.IsPackage, child.Version = true, ix.table.Label(rec)
		}
		children = append(children, child)
	}
	return children, false
}

// Len reports the number of packages held in the index.
func (ix *Index) Len() int {
	if ix == nil {
		return 0
	}
	return ix.table.Len()
}

// Markdown renders the Doc as hover markdown: the package name in bold followed
// by its version in backticks, the description, and a Homepage line, separated by
// blank lines. The name falls back to the attribute path when pname is empty; the
// version, description, and homepage lines are omitted when empty.
func (d *Doc) Markdown() string {
	name := d.Pname
	if name == "" {
		name = d.Attr
	}
	head := "**" + name + "**"
	if d.Version != "" {
		head += " `" + d.Version + "`"
	}
	blocks := []string{head}

	if desc := strings.TrimRight(d.Description, " \t\r\n"); desc != "" {
		blocks = append(blocks, desc)
	}
	if d.Homepage != "" {
		blocks = append(blocks, "*Homepage:* "+homepageMarkdown(d.Homepage))
	}
	return strings.Join(blocks, "\n\n")
}

// homepageMarkdown renders a homepage as a markdown link labelled by the URL
// itself when it parses as an http(s) URL with a host; anything else (a bare
// "see readme", a mailto:, a malformed value) stays plain text, defensively, so
// only a real web address becomes a clickable link.
func homepageMarkdown(homepage string) string {
	if u, err := url.Parse(homepage); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return "[" + homepage + "](" + homepage + ")"
	}
	return homepage
}
