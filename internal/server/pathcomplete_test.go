package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func pathTester(t *testing.T) *slotTester {
	t.Helper()
	s := newSlotTester(t)
	outer := t.TempDir()
	s.root = filepath.Join(outer, "sub")
	for _, name := range []string{
		"sub/modules/nested/default.nix", "sub/modules/web.nix", "sub/modules/with space.nix", "sub/modules/ünï.nix",
		"sub/mod.nix", "sub/.hidden.nix", "sub/a+b_c-d.nix", "sibling.nix",
	} {
		path := filepath.Join(outer, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, "1")
	}
	return s
}

func TestCompletionPaths(t *testing.T) {
	s := pathTester(t)
	top := []string{"a+b_c-d.nix", "mod.nix", "modules"}
	for _, tc := range []slotCase{
		{"blank", "{ imports = [ ./▮ ]; }", top},
		{"blank, missing brackets", "{ imports = [ ./▮", top},
		{"typed", "{ imports = [ ./mod▮ ]; }", []string{"mod.nix", "modules"}},
		{"typed with a dot", "import ./mod.▮", []string{"mod.nix"}},
		{"subdirectory", "import ./modules/▮", []string{"nested", "web.nix"}},
		{"parent", "import ../▮", []string{"sibling.nix", "sub"}},
		{"parent and down", "import ../sub/mod▮", []string{"mod.nix", "modules"}},
		{"hidden", "import ./.▮", []string{".hidden.nix"}},
		{"missing directory", "import ./nope/▮", nil},
		{"a file is no directory", "import ./mod.nix/▮", nil},
		{"CRLF and multi-byte", "{\r\n a = \"日本😀\"; b = ./mod▮;\r\n}", []string{"mod.nix", "modules"}},
		{"missing semicolon", "{ a = ./mod▮\n b = 1; }", []string{"mod.nix", "modules"}},
		{"interpolation in a string", "\"${./mod▮}\"", []string{"mod.nix", "modules"}},

		{"plain string", "\"./mod▮\"", nil},
		{"indented string", "''\n ./mod▮''", nil},
		{"comment", "# ./mod▮", nil},
		{"after an interpolated path", "./a/${x}/./▮", nil},
		{"attribute name", "{ ./mod▮ }", nil},
		{"uri", "https://a/../▮", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list, _ := s.complete(t, tc.src)
			if got := listLabels(list); !slices.Equal(got, tc.want) {
				t.Errorf("%s\n got %v\nwant %v", tc.src, got, tc.want)
			}
		})
	}
	if _, applied := s.complete(t, "[ ./mo▮d.n ]"); applied["modules"] != "[ ./modules ]" {
		t.Errorf("edit in the middle of a name gives %q", applied["modules"])
	}
	list, _ := s.complete(t, "./mod▮")
	if file, dir := itemByLabel(t, list, "mod.nix").Kind, itemByLabel(t, list, "modules").Kind; file != 17 || dir != 19 {
		t.Errorf("kinds = %d and %d, want 17 for the file and 19 for the directory", file, dir)
	}
}

func TestCompletionPathsCapped(t *testing.T) {
	s := pathTester(t)
	for i := range 150 {
		writeFile(t, filepath.Join(s.root, fmt.Sprintf("many%03d.nix", i)), "1")
	}
	list, _ := s.complete(t, "./many▮")
	if list == nil || len(list.Items) != 100 || !list.IsIncomplete {
		t.Fatalf("150 files gave %d items, want 100 and an incomplete list", len(listLabels(list)))
	}
	if list, _ = s.complete(t, "./many14▮"); len(listLabels(list)) != 10 || list.IsIncomplete {
		t.Fatalf("narrowed list has %d items, want all 10", len(listLabels(list)))
	}
}

// A FIFO blocks whoever opens it, and neither it nor a link to a device is a file
// that Nix can import.
func TestCompletionPathsSkipSpecialFiles(t *testing.T) {
	s := pathTester(t)
	if err := syscall.Mkfifo(filepath.Join(s.root, "pipe"), 0o600); err != nil {
		t.Skip(err)
	}
	for link, target := range map[string]string{"pdevice": "/dev/zero", "pdir": "modules", "pbroken": "nowhere"} {
		if err := os.Symlink(target, filepath.Join(s.root, link)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		list, _ := s.complete(t, "./p▮")
		if got := listLabels(list); !slices.Equal(got, []string{"pdir"}) {
			t.Errorf("got %v, want only the linked directory", got)
		}
		if list, _ := s.complete(t, "./pipe/▮"); list != nil {
			t.Errorf("a FIFO listed %v", listLabels(list))
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("completion waits for a FIFO")
	}
}
