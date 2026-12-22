package packages

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset/table"
)

func newIndex(docs []Doc) *Index {
	var b table.Builder
	for _, doc := range docs {
		if err := add(&b, doc); err != nil {
			panic(err) // a Doc is all strings
		}
	}
	return &Index{table: b.Build()}
}

func loadFixture(t *testing.T) *Index {
	t.Helper()
	f, err := os.Open("testdata/packages.fixture.json")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()
	ix, err := ParseStream(f)
	if err != nil {
		t.Fatalf("ParseStream fixture: %v", err)
	}
	return ix
}

func TestParseStreamCount(t *testing.T) {
	ix := loadFixture(t)
	// Six well-formed entries; the malformed "broken" entry is skipped.
	if got := ix.Len(); got != 6 {
		t.Fatalf("Len = %d, want 6", got)
	}
}

func TestParseStreamFields(t *testing.T) {
	ix := loadFixture(t)
	doc, ok := ix.Lookup(SplitAttr("claude-code"))
	if !ok {
		t.Fatal("claude-code not found")
	}
	if doc.Pname != "claude-code" {
		t.Errorf("Pname = %q, want claude-code", doc.Pname)
	}
	if doc.Version != "2.1.193" {
		t.Errorf("Version = %q, want 2.1.193", doc.Version)
	}
	if doc.Description != "Agentic coding tool that lives in your terminal" {
		t.Errorf("Description = %q", doc.Description)
	}
	if doc.Homepage != "https://github.com/anthropics/claude-code" {
		t.Errorf("Homepage = %q", doc.Homepage)
	}

	htop, ok := ix.Lookup(SplitAttr("htop"))
	if !ok || htop.Version != "3.5.1" || htop.Description != "Interactive process viewer" {
		t.Errorf("htop = %+v, want 3.5.1 / Interactive process viewer", htop)
	}
}

func TestParseStreamDottedKey(t *testing.T) {
	ix := loadFixture(t)
	doc, ok := ix.Lookup(SplitAttr("python312Packages.requests"))
	if !ok {
		t.Fatal("dotted key python312Packages.requests not found")
	}
	if doc.Pname != "python3.12-requests" || doc.Version != "2.32.3" {
		t.Errorf("dotted doc = %+v", doc)
	}
}

func TestParseStreamListHomepage(t *testing.T) {
	ix := loadFixture(t)
	doc, ok := ix.Lookup(SplitAttr("hello"))
	if !ok {
		t.Fatal("hello not found")
	}
	if doc.Homepage != "https://www.gnu.org/software/hello/" {
		t.Errorf("Homepage = %q, want first list element", doc.Homepage)
	}
}

func TestParseStreamSkipsMalformed(t *testing.T) {
	ix := loadFixture(t)
	if _, ok := ix.Lookup(SplitAttr("broken")); ok {
		t.Error("malformed entry \"broken\" should be skipped")
	}
	// git has no meta.homepage; it still parses with an empty homepage.
	git, ok := ix.Lookup(SplitAttr("git"))
	if !ok || git.Homepage != "" {
		t.Errorf("git = %+v, want empty homepage", git)
	}
}

func TestParseStreamTopLevelArrayErrors(t *testing.T) {
	if _, err := ParseStream(strings.NewReader(`[1,2,3]`)); err == nil {
		t.Fatal("ParseStream(array) = nil error, want rejection")
	}
}

func TestReopen(t *testing.T) {
	ix := loadFixture(t)
	back, err := Open(ix.Bytes())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if back.Len() != ix.Len() {
		t.Fatalf("round-trip Len = %d, want %d", back.Len(), ix.Len())
	}
	for _, attr := range []string{"claude-code", "python312Packages.requests", "hello"} {
		a, _ := ix.Lookup(SplitAttr(attr))
		b, ok := back.Lookup(SplitAttr(attr))
		if !ok {
			t.Fatalf("round-trip lost %q", attr)
		}
		if *a != *b {
			t.Errorf("round-trip %q = %+v, want %+v", attr, *b, *a)
		}
	}
}

// childNames renders children for comparison; a name that only groups packages
// carries a trailing dot.
func childNames(children []Child) string {
	var out []string
	for _, c := range children {
		if !c.IsPackage {
			c.Name += "."
		}
		out = append(out, c.Name)
	}
	return strings.Join(out, " ")
}

func TestChildren(t *testing.T) {
	ix := loadFixture(t)
	for _, tt := range []struct {
		ns     []string
		prefix string
		limit  int
		want   string
		more   bool
	}{
		{limit: 10, want: "claude-code git go hello htop python312Packages."},
		{limit: 6, want: "claude-code git go hello htop python312Packages."},
		{limit: 3, want: "claude-code git go", more: true},
		{limit: 0, more: true},
		{prefix: "cl", limit: 10, want: "claude-code"},
		{prefix: "claude-code", limit: 10, want: "claude-code"},
		{prefix: "zzz", limit: 10},
		{ns: []string{"python312Packages"}, limit: 10, want: "requests"},
		{ns: []string{"python312Packages"}, prefix: "x", limit: 10},
		{ns: []string{"python312"}, limit: 10},
		{ns: []string{"git"}, limit: 10},
	} {
		got, more := ix.Children(tt.ns, tt.prefix, tt.limit)
		if childNames(got) != tt.want || more != tt.more {
			t.Errorf("Children(%v, %q, %d) = %q, %v; want %q, %v", tt.ns, tt.prefix, tt.limit, childNames(got), more, tt.want, tt.more)
		}
	}
}

// TestNamespaceDoesNotHideSiblings covers a package set larger than any limit:
// its members must not use up the room of the names sorted after it.
func TestNamespaceDoesNotHideSiblings(t *testing.T) {
	docs := []Doc{{Attr: "rake"}, {Attr: "ripgrep"}, {Attr: "ruby"}, {Attr: "rPackages"}, {Attr: "rPackages-doc"}}
	for i := range 10_000 {
		docs = append(docs, Doc{Attr: fmt.Sprintf("rPackages.p%05d", i)})
	}
	got, more := newIndex(docs).Children(nil, "r", 5)
	if want := "rPackages rPackages-doc rake ripgrep ruby"; childNames(got) != want || more {
		t.Errorf("Children(r) = %q, %v; want %q, false", childNames(got), more, want)
	}
}

func TestSplitAttr(t *testing.T) {
	for attr, want := range map[string][]string{
		"git":                               {"git"},
		"python3Packages.requests":          {"python3Packages", "requests"},
		`rubyPackages."http_parser.rb"`:     {"rubyPackages", "http_parser.rb"},
		`"0x0"`:                             {"0x0"},
		`haskellPackages."3d-graphics".doc`: {"haskellPackages", "3d-graphics", "doc"},
		`a."quo\"te".b`:                     {"a", `quo"te`, "b"},
	} {
		if got := SplitAttr(attr); !slices.Equal(got, want) {
			t.Errorf("SplitAttr(%s) = %q, want %q", attr, got, want)
		}
		if got := JoinAttr(want); got != attr {
			t.Errorf("JoinAttr(%q) = %s, want %s", want, got, attr)
		}
	}
}

// TestQuotedDotIsOneSegment covers keys such as rubyPackages."http_parser.rb",
// whose quoted dot does not separate names.
func TestQuotedDotIsOneSegment(t *testing.T) {
	ix := newIndex([]Doc{{Attr: `rubyPackages."http_parser.rb"`, Version: "0.8.0"}, {Attr: "rubyPackages.rake"}})
	got, _ := ix.Children([]string{"rubyPackages"}, "", 10)
	if want := "http_parser.rb rake"; childNames(got) != want {
		t.Errorf("Children = %q, want %q", childNames(got), want)
	}
	if doc, ok := ix.Lookup([]string{"rubyPackages", "http_parser.rb"}); !ok || doc.Version != "0.8.0" {
		t.Errorf("Lookup = %+v, %v; want version 0.8.0", doc, ok)
	}
}

func TestQuotedKeyRoundTrip(t *testing.T) {
	const attr = `nodePackages."@angular/cli"`
	ix, err := Open(newIndex([]Doc{{Attr: attr, Version: "1"}}).Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if doc, ok := ix.Lookup([]string{"nodePackages", "@angular/cli"}); !ok || doc.Attr != attr {
		t.Errorf("Lookup = %+v, %v; want the entry under its published key", doc, ok)
	}
}

func TestOddFieldKeepsPackage(t *testing.T) {
	ix, err := ParseStream(strings.NewReader(`{"packages":{"odd":{"version":7,"pname":"odd","meta":{"description":"kept","homepage":{}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if doc, ok := ix.Lookup([]string{"odd"}); !ok || *doc != (Doc{Attr: "odd", Pname: "odd", Description: "kept"}) {
		t.Errorf("Lookup(odd) = %+v, %v; want the entry with only its version blank", doc, ok)
	}
}

func TestParseStreamRejectsDamage(t *testing.T) {
	const whole = `{"version":2,"packages":{"git":{"pname":"git"}}}`
	for n := range len(whole) {
		if _, err := ParseStream(strings.NewReader(whole[:n])); err == nil {
			t.Errorf("ParseStream(%s) = nil error, want one for a cut document", whole[:n])
		}
	}
	for _, tail := range []string{"x", "{}", "]"} {
		if _, err := ParseStream(strings.NewReader(whole + tail)); err == nil {
			t.Errorf("ParseStream accepted %q after the document", tail)
		}
	}
	if _, err := ParseStream(strings.NewReader(whole + "\n")); err != nil {
		t.Errorf("ParseStream rejected a trailing newline: %v", err)
	}
}

func TestNilIndex(t *testing.T) {
	var ix *Index
	if _, ok := ix.Lookup([]string{"git"}); ok || ix.Len() != 0 {
		t.Error("nil index is not empty")
	}
	if got, more := ix.Children(nil, "", 10); got != nil || more {
		t.Errorf("nil.Children = %v, %v; want none", got, more)
	}
}

func TestMisspelled(t *testing.T) {
	ix := loadFixture(t)
	for name, want := range map[string]bool{
		"git":               false, // in the data
		"python312Packages": false, // a set in the data
		"youtube-dl":        false, // in the list
		"lib":               false,
		"fetchFromGitHub":   false,
		"htoop":             true,
		"Regenerate":        true, // a word of the header
	} {
		if got := ix.Misspelled(name); got != want {
			t.Errorf("Misspelled(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestKnownFindsEveryName(t *testing.T) {
	for line := range strings.Lines(names) {
		if name := strings.TrimSpace(line); !strings.HasPrefix(name, "#") && !Known(name) {
			t.Errorf("Known(%q) = false", name)
		}
	}
	for _, name := range []string{"", "!", "a", "htoop", "zzzz", "\x7f"} {
		if Known(name) {
			t.Errorf("Known(%q) = true", name)
		}
	}
}

// TestNamesFile guards the format Misspelled relies on, and the size a broken
// regeneration would lose.
func TestNamesFile(t *testing.T) {
	var list []string
	for line := range strings.Lines(names) {
		if !strings.HasSuffix(line, "\n") || strings.TrimSpace(line)+"\n" != line {
			t.Fatalf("badly formed line %q", line)
		}
		if !strings.HasPrefix(line, "#") {
			list = append(list, line)
		}
	}
	if len(list) < 25_000 || !slices.IsSorted(list) {
		t.Errorf("%d names, sorted %v; want at least 25000, sorted", len(list), slices.IsSorted(list))
	}
}

func TestMarkdownGolden(t *testing.T) {
	ix := loadFixture(t)

	doc, ok := ix.Lookup(SplitAttr("claude-code"))
	if !ok {
		t.Fatal("claude-code not found")
	}
	want := "**claude-code** `2.1.193`\n\n" +
		"Agentic coding tool that lives in your terminal\n\n" +
		"*Homepage:* [https://github.com/anthropics/claude-code](https://github.com/anthropics/claude-code)"
	if got := doc.Markdown(); got != want {
		t.Errorf("Markdown mismatch:\n got:\n%s\nwant:\n%s", got, want)
	}

	git, _ := ix.Lookup(SplitAttr("git"))
	wantGit := "**git** `2.49.0`\n\nDistributed version control system"
	if got := git.Markdown(); got != wantGit {
		t.Errorf("git Markdown mismatch:\n got:\n%s\nwant:\n%s", got, wantGit)
	}
}

// TestMarkdownHomepageNonURL proves a homepage that does not parse as an http(s)
// URL stays plain text rather than becoming a (broken) markdown link.
func TestMarkdownHomepageNonURL(t *testing.T) {
	d := &Doc{Pname: "odd", Version: "1.0", Homepage: "see readme"}
	want := "**odd** `1.0`\n\n*Homepage:* see readme"
	if got := d.Markdown(); got != want {
		t.Errorf("Markdown = %q, want %q", got, want)
	}
}

func TestMarkdownFallsBackToAttr(t *testing.T) {
	d := &Doc{Attr: "some.attr", Version: "1.0"}
	want := "**some.attr** `1.0`"
	if got := d.Markdown(); got != want {
		t.Errorf("Markdown = %q, want %q", got, want)
	}
}
