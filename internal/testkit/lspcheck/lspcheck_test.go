package lspcheck

import (
	"slices"
	"testing"
)

func TestValidate(t *testing.T) {
	const uri, other = "file:///a.nix", "file:///b.nix"
	// The emoji is two UTF-16 units, so line 1 has the positions 0, 1, 3 and 4.
	docs := map[string][]byte{
		uri:   []byte("abc\nx😀y\n"),
		other: []byte("long line\n"),
	}
	span := func(start, end string) string { return `{"start":` + start + `,"end":` + end + `}` }
	at := func(line, character string) string { return `{"line":` + line + `,"character":` + character + `}` }
	first := span(at("0", "0"), at("0", "3"))
	edit := func(from, to string) string {
		return `{"newText":"n","range":` + span(at("0", from), at("0", to)) + `}`
	}

	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{"null result", `null`, nil},
		{"empty list", `[]`, nil},
		{"not JSON", `{`, []string{""}},
		{"null diagnostics", `{"uri":"` + uri + `","diagnostics":null}`, []string{"diagnostics"}},
		{"null in a list", `[null]`, []string{"[0]"}},
		{"null completion items", `{"isIncomplete":false,"items":null}`, []string{"items"}},
		{"opaque values may be null", `[{"data":null,"command":{"arguments":[null]}}]`, nil},
		{"range in the document", `[{"range":` + first + `}]`, nil},
		{"range at the end", `[{"range":` + span(at("2", "0"), at("2", "0")) + `}]`, nil},
		{"range after the last line", `[{"range":` + span(at("0", "0"), at("3", "0")) + `}]`, []string{"[0].range"}},
		{"range after the end of a line", `[{"range":` + span(at("0", "0"), at("0", "4")) + `}]`, []string{"[0].range"}},
		{"range inside a surrogate pair", `[{"range":` + span(at("1", "0"), at("1", "2")) + `}]`, []string{"[0].range"}},
		{"range ends before it starts", `[{"range":` + span(at("0", "2"), at("0", "1")) + `}]`, []string{"[0].range"}},
		{"negative line", `[{"range":` + span(at("-1", "0"), at("0", "1")) + `}]`, []string{"[0].range"}},
		{"location in another document", `{"uri":"` + other + `","range":` + span(at("0", "0"), at("0", "9")) + `}`, nil},
		{"location outside another document", `{"uri":"` + other + `","range":` + span(at("0", "0"), at("1", "1")) + `}`, []string{"range"}},
		{"location in an unknown document", `{"uri":"file:///c.nix","range":` + span(at("9", "0"), at("9", "9")) + `}`, nil},
		{"selection inside the range", `[{"range":` + first + `,"selectionRange":` + span(at("0", "1"), at("0", "2")) + `}]`, nil},
		{"selection outside the range", `[{"range":` + span(at("0", "1"), at("0", "2")) + `,"selectionRange":` + first + `}]`, []string{"[0].selectionRange"}},
		{"nested symbol", `[{"children":[{"range":` + span(at("7", "0"), at("7", "0")) + `}]}]`, []string{"[0].children[0].range"}},
		{"folding range", `[{"startLine":0,"endLine":1}]`, nil},
		{"folding range after the last line", `[{"startLine":0,"endLine":3}]`, []string{"[0]"}},
		{"edits side by side", `{"changes":{"` + uri + `":[` + edit("1", "2") + `,` + edit("0", "1") + `]}}`, nil},
		{"edits that overlap", `{"changes":{"` + uri + `":[` + edit("1", "3") + `,` + edit("0", "2") + `]}}`, []string{"changes." + uri}},
		{"edits in another document", `{"changes":{"` + other + `":[` + edit("4", "9") + `]}}`, nil},
		{"null edits", `{"changes":{"` + uri + `":null}}`, []string{"changes." + uri}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := Validate(uri, []byte(tc.body), docs)
			var got []string
			for _, problem := range problems {
				got = append(got, problem.Path)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("problems = %v, want paths %q", problems, tc.want)
			}
		})
	}
}
