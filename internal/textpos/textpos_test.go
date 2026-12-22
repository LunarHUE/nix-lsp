package textpos

import (
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// scanPosition is the obvious linear conversion, kept as the oracle for Index.
func scanPosition(content []byte, offset int) Position {
	pos := Position{}
	for i := 0; i < offset && i < len(content); {
		if content[i] == '\r' && i+1 < len(content) && content[i+1] == '\n' {
			if offset == i+1 {
				return pos
			}
			i++
		}
		if content[i] == '\n' || content[i] == '\r' {
			pos.Line++
			pos.Character = 0
			i++
			continue
		}
		r, size := utf8.DecodeRune(content[i:])
		pos.Character += len(utf16.Encode([]rune{r}))
		i += size
	}
	return pos
}

func checkAgainstScan(t *testing.T, content []byte) {
	t.Helper()
	x := NewIndex(content)
	for off := 0; off <= len(content); off++ {
		want := scanPosition(content, off)
		if got := x.PositionAt(off); got != want {
			t.Fatalf("PositionAt(%q, %d) = %+v, want %+v", content, off, got, want)
		}
	}
	for i := 0; i < len(content); {
		inTerminator := i > 0 && content[i-1] == '\r' && content[i] == '\n'
		if !inTerminator {
			if got := x.OffsetAt(x.PositionAt(i)); got != i {
				t.Fatalf("OffsetAt(PositionAt(%q, %d)) = %d", content, i, got)
			}
		}
		_, size := utf8.DecodeRune(content[i:])
		i += size
	}
}

var samples = []string{
	"", "\n", "\r", "\r\n", "\n\r", "a", "a\nb", "a\r\nb\r\n", "let a = 1;\rin a",
	"a😀b", "😀\n😀é\n", "é\r\n漢字x\r😀", "\xff\xfeab\n\xe6\xbc", "\ufeff{ }\n",
	"x = \"\ufffd\";", "\x00a\n",
}

func TestIndexMatchesScan(t *testing.T) {
	for _, s := range samples {
		checkAgainstScan(t, []byte(s))
	}
}

func FuzzIndexMatchesScan(f *testing.F) {
	for _, s := range samples {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, content []byte) {
		if len(content) > 200 {
			t.Skip()
		}
		checkAgainstScan(t, content)
	})
}

func TestOffsetAtClamps(t *testing.T) {
	x := NewIndex([]byte("ab\r\n😀c\nd"))
	for _, tc := range []struct {
		pos  Position
		want int
	}{
		{Position{0, 2}, 2},
		{Position{0, 3}, 2}, // past the end stays on its line, before "\r\n"
		{Position{0, math.MaxInt}, 2},
		{Position{1, 1}, 8}, // between surrogate halves
		{Position{1, 2}, 8},
		{Position{1, 3}, 9},
		{Position{1, 4}, 9},
		{Position{2, 99}, 11},
		{Position{3, 0}, 11},
		{Position{math.MaxInt, 0}, 11},
		{Position{-1, 5}, 0},
		{Position{1, -5}, 4},
	} {
		if got := x.OffsetAt(tc.pos); got != tc.want {
			t.Errorf("OffsetAt(%+v) = %d, want %d", tc.pos, got, tc.want)
		}
	}
}

// TestOnlyTextposConvertsUTF16 keeps this package the single owner of position
// conversion. Production code elsewhere has no reason to import unicode/utf16.
func TestOnlyTextposConvertsUTF16(t *testing.T) {
	seen := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			seen++
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				if imp.Path.Value == `"unicode/utf16"` {
					t.Errorf("%s converts UTF-16 itself; use internal/textpos", path)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 20 {
		t.Fatalf("only %d source files checked", seen)
	}
}
