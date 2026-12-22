// Package renamed knows the options that NixOS and Home Manager renamed or
// removed, and in which release. The table comes from the option modules of each
// release, see gen. It is read from the binary on first use, and only a project
// whose lock file names a known release ever needs it.
package renamed

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
)

// System is a module system with its own options.
type System byte

// The systems in the table.
const (
	NixOS       System = 'n'
	HomeManager System = 'h'
)

// Kind says what happened to an option.
type Kind byte

// The kinds of change. The zero Kind means the option is not in the table.
const (
	Renamed Kind = 'R' // Text is the new path, and the value stays the same
	Changed Kind = 'C' // Text is the new path, which takes another value
	Removed Kind = 'X' // Text is the maintainers' advice, which may be empty
)

// Entry is what the table says about an option.
type Entry struct {
	Kind Kind
	Text string
	// Shared reports that another module system may have an option at this path.
	Shared bool
}

// MaxNames is more than the number of names in any path in the table.
const MaxNames = 16

//go:embed table.txt.gz
var packed []byte

// table holds sorted lines of path, system and state, kind, and text, separated
// by tabs. Lines are in the order of their states within a path and system.
var table = sync.OnceValue(func() string {
	gz, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return ""
	}
	text, err := io.ReadAll(gz)
	if err != nil {
		return ""
	}
	return string(text)
})

// Lookup returns what had happened to the option at path, spelled the way
// syntax.QuoteAttr spells names, by the given state of the system. For an option
// that moved more than once it gives the last move.
func Lookup(system System, state int, path string) Entry {
	if state <= 0 {
		return Entry{}
	}
	entry := lookup(system, state, path)
	for range 5 {
		if entry.Kind != Renamed {
			break
		}
		next := lookup(system, state, entry.Text)
		if next.Kind == 0 {
			break
		}
		next.Shared = entry.Shared
		entry = next
	}
	return entry
}

func lookup(system System, state int, path string) Entry {
	text := table()
	// Find the first line at or after the path's own.
	lo, hi := 0, len(text)
	for lo < hi {
		mid := lo + (hi-lo)/2
		start := strings.LastIndexByte(text[:mid], '\n') + 1
		name, _, _ := strings.Cut(text[start:], "\t")
		if name < path {
			lo = start + strings.IndexByte(text[start:], '\n') + 1
		} else {
			hi = start
		}
	}
	var found Entry
	for line := range strings.Lines(text[lo:]) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 4)
		if fields[0] != path {
			break
		}
		if fields[1][0] != byte(system) || int(fields[1][1]-'0') > state {
			continue
		}
		kind := fields[2][0]
		found = Entry{Kind: Kind(kind &^ 0x20), Text: fields[3], Shared: kind&0x20 == 0}
		if kind == '-' {
			found = Entry{}
		}
	}
	return found
}

// Releases says which state of each system a project uses, counted from 1. Zero
// means that it is unknown.
type Releases struct{ NixOS, HomeManager int }

// ReleasesOf returns the states that match the project's lock file. A project
// may lock a system more than once, and nothing says which file uses which, so
// the oldest counts. A fork or a pinned revision has no known state. One that is
// not the main nixpkgs is ignored, since those serve for single packages.
func ReleasesOf(l *flake.Lock) Releases {
	if l == nil {
		return Releases{}
	}
	const unset = 1 << 30
	out := Releases{unset, unset}
	for name := range l.Nodes[l.Root].Inputs {
		node, ok := l.Resolve(name)
		if !ok || node.Locked == nil || node.Original == nil {
			continue
		}
		switch branch, system := branchOf(node.Original); {
		case system == NixOS && branch != "":
			out.NixOS = min(out.NixOS, stateOf(NixOSStates, branch, node.Locked.LastModified))
		case system == HomeManager:
			out.HomeManager = min(out.HomeManager, stateOf(HomeManagerStates, branch, node.Locked.LastModified))
		case name == "nixpkgs":
			out.NixOS = 0
		}
	}
	if out.NixOS == unset {
		out.NixOS = 0
	}
	if out.HomeManager == unset {
		out.HomeManager = 0
	}
	return out
}

// channelURL matches the tarballs of the NixOS channels.
var channelURL = regexp.MustCompile(`^https://(?:channels\.nixos\.org|nixos\.org/channels)/([^/]+)`)

// branchOf returns the branch a reference follows, or "" when it follows none,
// and the system it is the official source of, or 0.
func branchOf(ref *flake.SourceRef) (branch string, system System) {
	if m := channelURL.FindStringSubmatch(ref.URL); m != nil {
		return m[1], NixOS
	}
	branch = ref.Ref
	if branch == "" && ref.Rev == "" {
		branch = "master"
	}
	repo := strings.ToLower(ref.Owner + "/" + ref.Repo)
	if ref.Type != "github" {
		_, repo, _ = strings.Cut(strings.ToLower(ref.URL), "github.com/")
		repo = strings.TrimSuffix(repo, ".git")
	}
	switch repo {
	case "nixos/nixpkgs":
		return branch, NixOS
	case "nix-community/home-manager":
		return branch, HomeManager
	}
	return "", 0
}

var branchPattern = regexp.MustCompile(`^(?:master|main|(?:nixos|nixpkgs|release)-(?:unstable|(\d\d\.\d\d))(?:-small|-darwin)?)$`)

// stateOf returns the last state that a branch contains, given the time of the
// commit in use, or 0. A release branch contains no state after its release.
func stateOf(states []State, branch string, modified int64) int {
	m := branchPattern.FindStringSubmatch(branch)
	if m == nil {
		return 0
	}
	day := time.Unix(modified, 0).UTC().Format(time.DateOnly)
	for i, s := range slices.Backward(states) {
		if s.Date < day && (m[1] == "" || s.Release != "" && s.Release <= m[1]) {
			return i + 1
		}
	}
	return 0
}
