// Package systemd knows the settings of systemd's unit files.
//
// table.txt says which sections systemd reads each one from, and docs.txt.gz describes
// those that NixOS modules can set. gen.go writes both from the parser tables and the
// manual pages of systemd, whose licence is in LICENSE.systemd.
package systemd

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

//go:generate go run gen.go

//go:embed table.txt
var tableText string

// License is the LGPL, version 2.1, which systemd is under.
//
//go:embed LICENSE.systemd
var License string

//go:embed docs.txt.gz
var packed []byte

// options maps the NixOS options for the sections of a unit to the sections.
var options = map[string]string{
	"unitConfig": "Unit", "serviceConfig": "Service", "timerConfig": "Timer", "socketConfig": "Socket",
	"pathConfig": "Path", "mountConfig": "Mount", "automountConfig": "Automount", "sliceConfig": "Slice",
}

// Section returns the section that a NixOS option such as serviceConfig sets, or "".
func Section(option string) string { return options[option] }

// written maps keys that NixOS writes itself to the option that sets them. Writing such
// a key to unitConfig as well can conflict with NixOS's own.
var written = map[string]string{
	"After": "after", "Before": "before", "BindsTo": "bindsTo", "Conflicts": "conflicts",
	"Description": "description", "Documentation": "documentation", "OnFailure": "onFailure",
	"OnSuccess": "onSuccess", "PartOf": "partOf", "Requires": "requires", "Requisite": "requisite",
	"Upholds": "upholds", "Wants": "wants",
	"Alias": "aliases", "RequiredBy": "requiredBy", "UpheldBy": "upheldBy", "WantedBy": "wantedBy",
}

// NixOSOption returns the option of a unit that NixOS writes a key from, or "".
func NixOSOption(key string) string { return written[key] }

type keys struct {
	// sections maps each documented key to the sections that systemd reads it from.
	sections map[string][]string
	// known has those keys and the ones that the manual lacks, such as MemoryLimit.
	known map[string]bool
}

var tables = sync.OnceValue(func() keys {
	k := keys{map[string][]string{}, map[string]bool{}}
	for line := range strings.Lines(tableText) {
		sections, names, ok := strings.Cut(line, ": ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		set := strings.Fields(sections)
		for _, name := range strings.Fields(names) {
			k.known[name] = true
			if sections != "-" {
				k.sections[name] = set
			}
		}
	}
	return k
})

// Sections returns the sections that systemd reads a documented key from, or nil.
func Sections(name string) []string { return tables().sections[name] }

// Misspelled returns the setting of section that name is one typing mistake away from,
// or "" if that is not certain: name is or was a setting of any section, or it is as
// close to another one.
func Misspelled(section, name string) string {
	k := tables()
	if section == "" || k.known[name] || strings.HasPrefix(name, "X-") {
		return ""
	}
	near := ""
	for known := range k.known {
		if !editdist.OneMistake(name, known) {
			continue
		}
		if near != "" || !slices.Contains(k.sections[known], section) {
			return ""
		}
		near = known
	}
	return near
}

// Setting is what the manual says about a key.
type Setting struct {
	Name string
	// Page is the manual page, such as systemd.exec, and anchor the place in it.
	Page, anchor string
	sections     []string
	// Values has all values of a setting with a fixed list, where true and false stand
	// for a boolean. More says that others exist that have a part to fill in.
	Values []string
	More   bool
	// Text is Markdown.
	Text string
}

// docs holds the settings by name.
var docs = sync.OnceValue(func() []Setting {
	var all []Setting
	gz, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil
	}
	text, err := io.ReadAll(gz)
	if err != nil {
		return nil
	}
	for line := range strings.Lines(string(text)) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(f) != 6 {
			return nil
		}
		s := Setting{Name: f[0], Page: f[1], anchor: f[2], sections: strings.Fields(f[3]), Values: strings.Fields(f[4]), Text: f[5]}
		if n := len(s.Values); n > 0 && s.Values[n-1] == "..." {
			s.Values, s.More = s.Values[:n-1], true
		}
		all = append(all, s)
	}
	return all
})

// Lookup returns what the manual says about a key in a section.
func Lookup(section, name string) (Setting, bool) {
	if !slices.Contains(Sections(name), section) {
		return Setting{}, false
	}
	var other Setting
	all := docs()
	at, _ := slices.BinarySearchFunc(all, name, func(s Setting, name string) int { return strings.Compare(s.Name, name) })
	for ; at < len(all) && all[at].Name == name; at++ {
		if slices.Contains(all[at].sections, section) {
			return all[at], true
		}
		other = all[at] // the section still accepts it, but the manual has it elsewhere
	}
	return other, other.Name != ""
}

// Settings returns the settings that the manual lists for a section, by name.
func Settings(section string) []Setting {
	var found []Setting
	for _, s := range docs() {
		if slices.Contains(s.sections, section) {
			found = append(found, s)
		}
	}
	return found
}

// NixValues returns the values as Nix source.
func (s Setting) NixValues() []string {
	var values []string
	for _, value := range s.Values {
		if value != "true" && value != "false" {
			value = syntax.QuoteString(value)
		}
		values = append(values, value)
	}
	return values
}

// Markdown describes the setting as one of section.
func (s Setting) Markdown(section string) string {
	text := "**" + s.Name + "** in `[" + section + "]`\n\n" + s.Text
	if len(s.Values) > 0 {
		text += "\n\nValues: `" + strings.Join(s.NixValues(), "`, `") + "`"
		if s.More {
			text += " and others"
		}
	}
	anchor := (&url.URL{Fragment: s.anchor}).EscapedFragment()
	anchor = strings.NewReplacer("(", "%28", ")", "%29").Replace(anchor)
	return text + "\n\n[" + s.Page + "(5)](https://www.freedesktop.org/software/systemd/man/latest/" + s.Page + ".html#" + anchor + ")"
}
