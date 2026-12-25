//go:build ignore

// gen writes table.txt, docs.txt.gz and LICENSE.systemd from the systemd sources. It
// needs the network; nixls itself only reads the results.
//
//	go run gen.go
//
// With -list it prints the documentation instead, to be read by a person.
//
// The manual pages of the documented release decide which keys are listed. The
// parser tables of that release and of some older ones add every section systemd
// reads a key from, documented or not. [Service] still accepts StartLimitBurst,
// for example, although the manual only lists it under [Unit]. A key that is only in
// a parser table goes to the last line of table.txt: it has been removed or renamed.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const documented = "v262"

// parserTables lists the releases whose parser tables say where systemd reads a key.
var parserTables = []string{"v230", "v247", "v255", documented}

// olderTables lists more releases, for the names of keys that are gone.
var olderTables = []string{"v38", "v44", "v183", "v195", "v205", "v208", "v212", "v215", "v219", "v222", "v225",
	"v235", "v239", "v243", "v250", "v252", "v258", "v260"}

// pages maps each manual page with unit file keys to the sections it documents.
var pages = map[string][]string{
	"systemd.unit":             {"Unit", "Install"},
	"systemd.service":          {"Service"},
	"systemd.socket":           {"Socket"},
	"systemd.timer":            {"Timer"},
	"systemd.path":             {"Path"},
	"systemd.mount":            {"Mount"},
	"systemd.automount":        {"Automount"},
	"systemd.swap":             {"Swap"},
	"systemd.scope":            {"Scope"},
	"systemd.slice":            {"Slice"},
	"systemd.exec":             {"Service", "Socket", "Mount", "Swap"},
	"systemd.kill":             {"Service", "Socket", "Mount", "Swap", "Scope"},
	"systemd.resource-control": {"Slice", "Scope", "Service", "Socket", "Mount", "Swap"},
}

// inNixOS has the sections that a NixOS option sets, which are the ones to describe.
var inNixOS = map[string]bool{"Unit": true, "Service": true, "Timer": true, "Socket": true, "Path": true,
	"Mount": true, "Automount": true, "Slice": true}

var (
	key        = regexp.MustCompile(`^([A-Z][A-Za-z0-9]*)=`)
	macroStart = regexp.MustCompile("(?:macro |m4_define\\(`)(\\w+_CONFIG_ITEMS)")
	macroKey   = regexp.MustCompile("^`?(?:\\{\\{type\\}\\}|\\$1)\\.(\\w+),\\s*(\\w+)")
	macroCall  = regexp.MustCompile(`(\w+_CONFIG_ITEMS)\('?(\w+)'?\)`)
	plainKey   = regexp.MustCompile(`(?m)^([A-Z][a-z]+)\.(\w+),\s*(\w+)`)
)

// setting is a key as one manual page documents it.
type setting struct {
	name, page, anchor string
	sections           []string
	paragraphs         []string
	// whole is the plain text of the entry, with code in backticks. choices has the values
	// that the head of the entry lists.
	whole   string
	choices []string
}

func main() {
	sections := map[string]map[string]bool{}
	add := func(key, section string) {
		if sections[key] == nil {
			sections[key] = map[string]bool{}
		}
		sections[key][section] = true
	}
	texts := fetchAll()
	var settings []setting
	for page := range pages {
		found := document(page, texts["man/"+page+".xml"])
		if len(found) == 0 {
			fatal("no keys in " + page)
		}
		settings = append(settings, found...)
	}
	for _, s := range settings {
		for _, section := range s.sections {
			add(s.name, section)
		}
	}
	gone := map[string]bool{}
	parsers := map[string]string{} // by section and key
	for _, release := range slices.Concat(olderTables, parserTables) {
		keys := parserTable(texts[release])
		if len(keys) < 300 {
			fatal("cannot read the parser table of " + release)
		}
		for _, k := range keys {
			if release == documented {
				parsers[k.section+" "+k.name] = k.parser
			}
			if sections[k.name] == nil {
				gone[k.name] = true
			} else if slices.Contains(parserTables, release) {
				add(k.name, k.section)
			}
		}
	}

	slices.SortFunc(settings, func(a, b setting) int {
		return strings.Compare(a.name+" "+a.page, b.name+" "+b.page)
	})
	values := map[string][]string{}
	for _, s := range settings {
		found := s.choices
		if found == nil {
			found = valuesOf(s.paragraphs)
		}
		if parser := parsers[s.sections[0]+" "+s.name]; found == nil && (parser == "config_parse_bool" || parser == "config_parse_tristate") {
			found = []string{"true", "false"}
		}
		if found == nil {
			found = setTo(s.whole)
		}
		if found != nil {
			values[s.name+" "+s.page] = found
		}
	}
	var docs strings.Builder
	for _, s := range settings {
		id := s.name + " " + s.page
		if m := sameAs.FindStringSubmatch(s.whole); m != nil && values[id] == nil &&
			parsers[s.sections[0]+" "+s.name] == parsers[s.sections[0]+" "+m[1]] {
			values[id] = values[m[1]+" "+s.page]
		}
		s.sections = slices.DeleteFunc(slices.Clone(s.sections), func(name string) bool { return !inNixOS[name] })
		if len(s.sections) == 0 {
			continue
		}
		if len(s.paragraphs) == 0 {
			fatal(s.name + " in " + s.page + " has no text")
		}
		text := summary(s.paragraphs)
		if m := marked.FindStringSubmatch(s.whole); m != nil && !aboutDefault.MatchString(text) {
			text += " Defaults to `" + m[1] + "`."
		}
		if text == "" || strings.ContainsAny(text, "\t\n") {
			fatal("cannot describe " + s.name)
		}
		fmt.Fprintln(&docs, strings.Join([]string{s.name, s.page, s.anchor, strings.Join(s.sections, " "), strings.Join(values[id], " "), text}, "\t"))
	}
	if slices.Contains(os.Args[1:], "-list") {
		fmt.Print(docs.String())
		return
	}
	write("table.txt", table(sections, gone))
	var packed bytes.Buffer
	w, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	io.WriteString(w, docs.String())
	w.Close()
	write("docs.txt.gz", packed.String())
	write("LICENSE.systemd", texts["LICENSE.LGPL2.1"])
	fmt.Printf("%d descriptions, %d bytes, %d packed\n", len(settings), docs.Len(), packed.Len())
}

func table(sections map[string]map[string]bool, gone map[string]bool) string {
	groups := map[string][]string{}
	for key, set := range sections {
		group := strings.Join(sorted(set), " ")
		groups[group] = append(groups[group], key)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Unit file keys by the sections systemd reads them from, documented in %s.\n", documented)
	b.WriteString("# Generated by gen.go. Each line is the sections, a colon and the keys. The line without\n")
	b.WriteString("# sections has the keys that the manual lacks: most of them are old names.\n")
	var order []string
	for group := range groups {
		order = append(order, group)
	}
	slices.Sort(order)
	for _, group := range order {
		slices.Sort(groups[group])
		fmt.Fprintf(&b, "%s: %s\n", group, strings.Join(groups[group], " "))
	}
	fmt.Fprintf(&b, "-: %s\n", strings.Join(sorted(gone), " "))
	return b.String()
}

func sorted(set map[string]bool) []string {
	var names []string
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

type parserKey struct{ section, name, parser string }

// parserTable returns the keys in the parser table of a release.
func parserTable(text string) []parserKey {
	var keys []parserKey
	macros := map[string][]parserKey{}
	macro := ""
	for line := range strings.Lines(text) {
		if m := macroStart.FindStringSubmatch(line); m != nil {
			macro = m[1]
		}
		if m := macroKey.FindStringSubmatch(line); m != nil {
			macros[macro] = append(macros[macro], parserKey{"", m[1], m[2]})
		}
	}
	for _, m := range macroCall.FindAllStringSubmatch(text, -1) {
		for _, k := range macros[m[1]] {
			if m[2] != "type" {
				keys = append(keys, parserKey{m[2], k.name, k.parser})
			}
		}
	}
	for _, m := range plainKey.FindAllStringSubmatch(text, -1) {
		keys = append(keys, parserKey{m[1], m[2], m[3]})
	}
	return keys
}

// node is an XML element, or text when it has no name.
type node struct {
	name, text string
	children   []*node
}

func parse(text string) *node {
	d := xml.NewDecoder(strings.NewReader(text))
	root := &node{}
	stack := []*node{root}
	for {
		token, err := d.Token()
		if err == io.EOF {
			return root
		}
		if err != nil {
			fatal(err.Error())
		}
		top := stack[len(stack)-1]
		switch token := token.(type) {
		case xml.StartElement:
			child := &node{name: token.Name.Local}
			top.children = append(top.children, child)
			stack = append(stack, child)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.children = append(top.children, &node{text: string(token)})
		}
	}
}

func (n *node) named(name string) []*node {
	var found []*node
	for _, child := range n.children {
		if child.name == name {
			found = append(found, child)
		}
	}
	return found
}

func (n *node) plain() string {
	text := n.text
	for _, child := range n.children {
		text += child.plain()
	}
	return text
}

// document returns the keys that head an entry in a manual page.
func document(page, text string) []setting {
	var found []setting
	seen := map[string]bool{}
	section := ""
	var walk func(n *node)
	walk = func(n *node) {
		if titles := n.named("title"); strings.HasPrefix(n.name, "refsect") && titles != nil {
			section = strings.TrimSpace(titles[0].plain())
		}
		if n.name == "varlistentry" {
			sections := pages[page]
			if page == "systemd.unit" {
				switch section {
				case "[Unit] Section Options", "Conditions and Asserts":
					sections = []string{"Unit"}
				case "[Install] Section Options":
					sections = []string{"Install"}
				default:
					sections = nil
				}
			}
			var names []string
			terms := n.named("term")
			for _, term := range terms {
				for _, v := range term.named("varname") {
					if m := key.FindStringSubmatch(v.plain()); m != nil && !seen[m[1]] {
						names = append(names, m[1])
					}
				}
			}
			for _, name := range names {
				if len(sections) == 0 {
					fatal(name + " is in an unknown part of " + page + ": " + section)
				}
				seen[name] = true
				item := n.named("listitem")[0]
				s := setting{name: name, page: page, anchor: words(terms[0].plain()), sections: sections, paragraphs: about(name, paragraphs(item))}
				var whole strings.Builder
				inline(&whole, item)
				s.whole = words(whole.String())
				for _, term := range terms {
					// A head such as DevicePolicy=auto|closed|strict.
					if _, list, _ := strings.Cut(words(term.plain()), name+"="); strings.Contains(list, "|") {
						s.choices = strings.Split(list, "|")
					}
				}
				found = append(found, s)
			}
		}
		for _, child := range n.children {
			walk(child)
		}
	}
	walk(parse(text))
	return found
}

// about drops what comes before the sentence on name in an entry that first describes
// another key.
func about(name string, paragraphs []string) []string {
	if len(paragraphs) == 0 || !startsWithKey.MatchString(paragraphs[0]) || strings.HasPrefix(paragraphs[0], "`"+name+"=`") {
		return paragraphs
	}
	for i, p := range paragraphs {
		if strings.HasPrefix(p, "`"+name+"=` ") {
			return paragraphs[i:]
		}
		if at := strings.Index(p, ". `"+name+"=` "); at >= 0 {
			return append([]string{p[at+2:]}, paragraphs[i+1:]...)
		}
	}
	return paragraphs
}

var startsWithKey = regexp.MustCompile("^`[A-Za-z]+=` ")

func words(text string) string { return strings.Join(strings.Fields(text), " ") }

// paragraphs returns the text of an entry as Markdown, up to the first thing in it that
// is not text, such as a table.
func paragraphs(item *node) []string {
	var out []string
	for _, para := range item.children {
		if para.name != "para" && para.name != "simpara" {
			continue
		}
		var b strings.Builder
		for _, n := range para.children {
			if slices.Contains([]string{"itemizedlist", "orderedlist", "variablelist", "table", "programlisting", "simplelist"}, n.name) {
				b.WriteString(" \x01. ") // the sentence around it is not whole
				continue
			}
			inline(&b, n)
		}
		if text := words(strings.ReplaceAll(b.String(), "``", "")); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func inline(b *strings.Builder, n *node) {
	switch n.name {
	case "":
		b.WriteString(strings.NewReplacer("*", `\*`, "_", `\_`, "<", `\<`, "[", `\[`).Replace(n.text))
	case "varname", "option", "literal", "filename", "constant", "command", "function", "replaceable", "programname":
		b.WriteString("`" + words(n.plain()) + "`")
	case "citerefentry":
		b.WriteString(words(n.named("refentrytitle")[0].plain()) + "(" + words(n.named("manvolnum")[0].plain()) + ")")
	case "emphasis":
		b.WriteString("*" + words(n.plain()) + "*")
	default:
		for _, child := range n.children {
			inline(b, child)
		}
	}
}

// sentences splits a paragraph. A full stop inside brackets or code ends nothing.
func sentences(text string) []string {
	var out []string
	start, depth, code := 0, 0, false
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '`':
			code = !code
		case '(':
			if !code {
				depth++
			}
		case ')':
			if !code {
				depth = max(0, depth-1)
			}
		case '.':
			rest := text[i+1:]
			if code || depth > 0 || rest != "" && rest[0] != ' ' || abbreviation(text[start:i+1]) {
				continue
			}
			if len(rest) > 1 && 'a' <= rest[1] && rest[1] <= 'z' {
				continue
			}
			out = append(out, strings.TrimSpace(text[start:i+1]))
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(text[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

func abbreviation(text string) bool {
	return strings.HasSuffix(text, "e.g.") || strings.HasSuffix(text, "i.e.") || strings.HasSuffix(text, "etc.") ||
		strings.HasSuffix(text, "resp.") || strings.HasSuffix(text, "vs.")
}

// A summary has text up to about enough bytes, and goes on after a paragraph that is
// shorter than short. With the sentences on single values it can reach most.
const enough, short, most = 420, 160, 1000

var (
	aboutValue   = regexp.MustCompile("^(If|When) (the setting is )?(set to )?`[a-z-]+`")
	aboutDefault = regexp.MustCompile(`(?i)\bdefaults? to\b|\bby default\b|\(the default\)|\(default\)|\bis the default\b|\bthe default (value )?is\b`)
	ownDefault   = regexp.MustCompile(`^(Defaults? to|If (unset|not set|not specified|unspecified), defaults to|By default,? |The default (value )?is|This (setting |option )?defaults to)`)
)

// summary returns the first sentences of an entry, and the one that has the default.
func summary(paragraphs []string) string {
	var kept []string
	length, hasDefault := 0, false
	take := func(s string) {
		kept = append(kept, s)
		length += len(s)
		hasDefault = hasDefault || aboutDefault.MatchString(s)
	}
	full := false
	for _, p := range paragraphs {
		if full || length >= short {
			break
		}
		for _, s := range sentences(p) {
			if length > short && length+len(s) > enough {
				full = true
			}
			if full {
				// The rest of the paragraph matters only where it explains a value.
				if aboutValue.MatchString(s) && !strings.Contains(s, "\x01") && length+len(s) <= most {
					take(s)
				}
				continue
			}
			if lead, _, cut := strings.Cut(s, "\x01"); cut || strings.HasSuffix(s, ":") {
				// It leads to a list, and is of use only when nothing else says what this is.
				if length == 0 {
					take(strings.TrimSuffix(strings.TrimRight(lead, " :"), ", where") + ".")
				}
				break
			}
			take(s)
		}
	}
	for _, p := range paragraphs {
		for _, s := range sentences(p) {
			if !hasDefault && ownDefault.MatchString(s) && !strings.Contains(s, "\x01") {
				take(s)
			}
		}
	}
	return strings.Join(kept, " ")
}

var (
	boolean  = regexp.MustCompile(`(?i)^((this )?(setting |option )?(takes|accepts|expects|is|a)|controls|if|specifies) .*?\bboolean\b|^Boolean`)
	oneOf    = regexp.MustCompile(`(?i)\b(one of the architecture identifiers|one of|either|a value of|a mount propagation setting)\b`)
	special  = regexp.MustCompile(`(?i)\bboolean\b[^.]*?\b(or|and)\b(.*)`)
	brackets = regexp.MustCompile(`\([^()]*\)`)
	codeSpan = regexp.MustCompile("`([^`]*)`")
	word     = regexp.MustCompile(`^[a-z0-9][a-z0-9+-]*$`)
	marked   = regexp.MustCompile("`([^`]+)` \\((?:the )?default\\)")
	sameAs   = regexp.MustCompile("(?:[Tt]akes the same values as|options are identical to those of) (?:the )?`(\\w+)=`")
	setsTo   = regexp.MustCompile("(?:If|When) (?:`\\w+=` is )?set to `([a-z0-9-]+)`")
	listOnly = regexp.MustCompile("^[ ,:]*(`[^`]*`|,|and|or|the|special|values?|strings?|one|of|either|literal|a|an|argument|parameter|value,|\\s)*(and controls .*|which controls .*)?[.;:]?$")
)

// setTo returns the values that text explains one by one, if they are three or more.
func setTo(text string) []string {
	var values []string
	for _, m := range setsTo.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(values, m[1]) {
			values = append(values, m[1])
		}
	}
	if len(values) < 3 {
		return nil
	}
	fmt.Fprintln(os.Stderr, "explained one by one:", values)
	return values
}

// valuesOf returns the values a setting takes when an entry lists them all, with true
// and false for a boolean. "..." at the end stands for more that have a part to fill in.
func valuesOf(paragraphs []string) []string {
	for _, p := range paragraphs {
		for _, s := range sentences(p) {
			s = brackets.ReplaceAllString(s, "")
			isBoolean := boolean.MatchString(s)
			list := ""
			if isBoolean {
				if m := special.FindStringSubmatch(s); m != nil {
					list = m[2]
				}
			} else if at := oneOf.FindStringIndex(s); at != nil {
				before := strings.ToLower(strings.TrimSpace(s[:at[0]]))
				if !slices.Contains([]string{"", "takes", "takes a string value,", "must be", "accepts", "this setting takes", "takes a policy type,",
					"takes a `syslog` log level,"}, before) {
					continue
				}
				list = s[at[1]:]
			} else {
				continue
			}
			var values []string
			open := false
			if isBoolean {
				values = []string{"true", "false"}
			}
			if list != "" {
				if !listOnly.MatchString(list) {
					fmt.Fprintln(os.Stderr, "not a list:", s)
					return nil
				}
				for _, m := range codeSpan.FindAllStringSubmatch(list, -1) {
					if strings.Contains(m[1], ":") {
						open = true
						continue
					}
					if !word.MatchString(m[1]) {
						fmt.Fprintln(os.Stderr, "not a value:", s)
						return nil
					}
					if !slices.Contains(values, m[1]) {
						values = append(values, m[1])
					}
				}
			}
			if open {
				values = append(values, "...")
			}
			return values
		}
	}
	return nil
}

// fetchAll returns every source by its path, and the parser tables by release.
func fetchAll() map[string]string {
	texts := map[string]string{}
	var mu sync.Mutex
	var wait sync.WaitGroup
	get := func(name string, paths ...string) {
		wait.Go(func() {
			text := fetch(paths...)
			mu.Lock()
			defer mu.Unlock()
			texts[name] = text
		})
	}
	for page := range pages {
		get("man/"+page+".xml", documented+"/man/"+page+".xml")
	}
	get("LICENSE.LGPL2.1", documented+"/LICENSE.LGPL2.1")
	for _, release := range slices.Concat(olderTables, parserTables) {
		get(release, release+"/src/core/load-fragment-gperf.gperf.in", release+"/src/core/load-fragment-gperf.gperf.m4",
			release+"/src/load-fragment-gperf.gperf.m4")
	}
	wait.Wait()
	return texts
}

// fetch returns the first of paths that exists.
func fetch(paths ...string) string {
	for _, path := range paths {
		resp, err := http.Get("https://raw.githubusercontent.com/systemd/systemd/" + path)
		if err != nil {
			fatal(err.Error())
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil && resp.StatusCode == http.StatusOK {
			return string(body)
		}
		if err != nil || resp.StatusCode != http.StatusNotFound {
			fatal(fmt.Sprintf("%s: %s %v", path, resp.Status, err))
		}
	}
	fatal("not found: " + strings.Join(paths, " "))
	return ""
}

func write(name, text string) {
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		fatal(err.Error())
	}
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, "gen:", message)
	os.Exit(1)
}
