package server

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// symbolFixture opens src, in which every "¦" marks a position, and returns the
// marked positions as [line, character].
func symbolFixture(t *testing.T, src string) (*Handler, string, [][2]int) {
	t.Helper()
	var marks [][2]int
	line, char := 0, 0
	for _, r := range src {
		switch r {
		case '¦':
			marks = append(marks, [2]int{line, char})
		case '\n':
			line, char = line+1, 0
		default:
			char++
		}
	}
	handler := newTestHandler()
	t.Cleanup(func() { handler.Close() })
	uri := mustURI(t, filepath.Join(t.TempDir(), "test.nix"))
	openDocument(t, handler, uri, strings.ReplaceAll(src, "¦", ""))
	return handler, uri, marks
}

func starts(ranges []protocolRange) [][2]int {
	var out [][2]int
	for _, r := range ranges {
		out = append(out, [2]int{r.Start.Line, r.Start.Character})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i][0] < out[j][0] || out[i][0] == out[j][0] && out[i][1] < out[j][1]
	})
	return out
}

func referenceStarts(t *testing.T, h *Handler, uri string, at [2]int) [][2]int {
	t.Helper()
	var ranges []protocolRange
	for _, l := range requestReferences(t, h, uri, at[0], at[1], true) {
		ranges = append(ranges, l.Range)
	}
	return starts(ranges)
}

func highlightStarts(t *testing.T, h *Handler, uri string, at [2]int) [][2]int {
	t.Helper()
	result, err := h.Handle(context.Background(), "textDocument/documentHighlight", positionParams(t, uri, at[0], at[1]))
	if err != nil {
		t.Fatal(err)
	}
	highlights, _ := result.([]DocumentHighlight)
	var ranges []protocolRange
	for _, hl := range highlights {
		ranges = append(ranges, hl.Range)
	}
	return starts(ranges)
}

func definitionStart(t *testing.T, h *Handler, uri string, at [2]int) ([2]int, bool) {
	t.Helper()
	result, err := h.Handle(context.Background(), "textDocument/definition", positionParams(t, uri, at[0], at[1]))
	if err != nil {
		t.Fatal(err)
	}
	location, ok := result.(*Location)
	if !ok || location == nil {
		return [2]int{}, false
	}
	return [2]int{location.Range.Start.Line, location.Range.Start.Character}, true
}

func hoverText(t *testing.T, h *Handler, uri string, at [2]int) string {
	t.Helper()
	result, err := h.Handle(context.Background(), "textDocument/hover", positionParams(t, uri, at[0], at[1]))
	if err != nil {
		t.Fatal(err)
	}
	hover, ok := result.(*Hover)
	if !ok || hover == nil {
		return ""
	}
	return hover.Contents.Value
}

// TestReferencesPlainInherit covers the inherit entry, which uses the outer name
// and defines the inner one. The last mark is where the cursor sits; the others
// are the expected references.
func TestReferencesPlainInherit(t *testing.T) {
	for _, src := range []string{
		"let ¦x = 1; in { inherit ¦x; y = ¦x; }",
		"let ¦x = 1; in let inherit ¦x; in ¦x",
		"¦x: rec { inherit ¦x; y = ¦x; }",
	} {
		handler, uri, marks := symbolFixture(t, src)
		if got := referenceStarts(t, handler, uri, marks[1]); !reflect.DeepEqual(got, marks) {
			t.Errorf("%s: references = %v, want %v", src, got, marks)
		}
		if got := highlightStarts(t, handler, uri, marks[1]); !reflect.DeepEqual(got, marks) {
			t.Errorf("%s: highlights = %v, want %v", src, got, marks)
		}
		if got, ok := definitionStart(t, handler, uri, marks[1]); !ok || got != marks[0] {
			t.Errorf("%s: definition = %v, %v, want %v", src, got, ok, marks[0])
		}
	}
}

// TestReferencesDottedRoots asks from every root and every use: `cfg` is one
// variable however many bindings spell it.
func TestReferencesDottedRoots(t *testing.T) {
	handler, uri, marks := symbolFixture(t, "let\n  ¦cfg.a = 1;\n  ¦cfg.b = ¦cfg.a;\nin ¦cfg.b")
	for _, at := range marks {
		if got := referenceStarts(t, handler, uri, at); !reflect.DeepEqual(got, marks) {
			t.Errorf("references at %v = %v, want %v", at, got, marks)
		}
		if got := highlightStarts(t, handler, uri, at); !reflect.DeepEqual(got, marks) {
			t.Errorf("highlights at %v = %v, want %v", at, got, marks)
		}
	}
}

func TestHoverDottedRoot(t *testing.T) {
	handler, uri, marks := symbolFixture(t, "let ¦cfg.a = 1; cfg.b.c = 2; in ¦cfg")
	for _, at := range marks {
		got := hoverText(t, handler, uri, at)
		if !strings.Contains(got, "cfg.a = 1;\ncfg.b.c = 2;") {
			t.Errorf("hover at %v = %q, want both definitions", at, got)
		}
	}
	handler, uri, marks = symbolFixture(t, "{ ¦services.nginx.enable = true; }")
	if got := hoverText(t, handler, uri, marks[0]); !strings.Contains(got, "services.nginx.enable = true;") {
		t.Errorf("hover on an attribute root = %q, want its path", got)
	}
}

// TestCaretAtIdentifierEnd puts the caret after the last letter, where editors
// leave it once a word is typed or double-clicked.
func TestCaretAtIdentifierEnd(t *testing.T) {
	handler, uri, marks := symbolFixture(t, "let ¦foo¦ = 1; in [ ¦foo¦ ]")
	want := [][2]int{marks[0], marks[2]}
	for _, at := range marks {
		if got, ok := definitionStart(t, handler, uri, at); !ok || got != marks[0] {
			t.Errorf("definition at %v = %v, %v, want %v", at, got, ok, marks[0])
		}
		if got := referenceStarts(t, handler, uri, at); !reflect.DeepEqual(got, want) {
			t.Errorf("references at %v = %v, want %v", at, got, want)
		}
		if got := hoverText(t, handler, uri, at); !strings.Contains(got, "**foo**") {
			t.Errorf("hover at %v = %q, want foo", at, got)
		}
	}
}
