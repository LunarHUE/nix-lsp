package options

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

// TestCorpusEveryOptionLoads checks the published files under
// $NIXLS_CORPUS/data: every entry must be found again under its own loc.
func TestCorpusEveryOptionLoads(t *testing.T) {
	dir := os.Getenv("NIXLS_CORPUS")
	if dir == "" {
		t.Skip("NIXLS_CORPUS is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "data", "*-options.json.br"))
	if len(files) == 0 {
		t.Fatal("no options files in the corpus")
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			f, err := os.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			data, err := io.ReadAll(brotli.NewReader(f))
			if err != nil {
				t.Fatal(err)
			}
			ix, err := Parse(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]struct{ Loc []string }
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatal(err)
			}
			pseudo := 0
			for name, entry := range raw {
				if strings.HasPrefix(entry.Loc[0], "<imports") {
					pseudo++ // not an option anyone can set
				} else if _, ok := ix.Lookup(entry.Loc); !ok {
					t.Errorf("%s is not found under its loc %q", name, entry.Loc)
				}
			}
			t.Logf("%d entries, %d skipped as <imports, index holds %d", len(raw), pseudo, ix.Len())
		})
	}
}
