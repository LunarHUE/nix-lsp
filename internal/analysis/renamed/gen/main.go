// Command gen writes table.txt.gz, the renamed and removed options of NixOS and
// Home Manager. It reads their module sources from GitHub as text and evaluates
// nothing. Run it with "go generate" after adding a state.
package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/renamed"
)

// Other module systems whose options may share a path with the two in the table.
const (
	nixDarwin = "nix-darwin/nix-darwin/b5cf18e386c429d26c9e53d47b03da68cf2121a0"
	devenv    = "cachix/devenv/16e9fae1ebbb34c5a8d5a80722a89ad012d45ce5"
)

// maxAdvice caps the text kept for a removed option, in bytes.
const maxAdvice = 200

// submodules are the first names of paths that start inside a submodule kept in a
// file of its own. All other such paths are one name long, and so are left out.
var submodules = map[string]bool{"getmail": true, "minifyStaticFiles": true}

// source is what one state of a repository says.
type source struct {
	shims   map[string]shim
	options map[string]bool // the paths it seems to use, true for a declared option
	skipped []string
	read    int
	oldest  int
}

func main() {
	verbose := flag.Bool("v", false, "list the calls that could not be read")
	flag.Parse()
	log.SetFlags(0)

	nixos := make([]source, len(renamed.NixOSStates))
	home := make([]source, len(renamed.HomeManagerStates))
	var darwin, dev source
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	read := func(out *source, repo, dir string, oldest int) {
		slots <- struct{}{}
		defer func() { <-slots }()
		s, err := fetch(repo, dir, oldest)
		if err != nil {
			log.Fatalf("%s: %v", repo, err)
		}
		*out = s
	}
	for i := range nixos {
		wg.Go(func() {
			read(&nixos[i], "NixOS/nixpkgs/"+renamed.NixOSStates[i].Rev, "nixos/modules/", 0)
			// Home Manager uses nixpkgs' lib, so the same rename may be silent.
			read(&home[i], "nix-community/home-manager/"+renamed.HomeManagerStates[i].Rev, "modules/", nixos[i].oldest)
		})
	}
	wg.Go(func() { read(&darwin, nixDarwin, "modules/", 0) })
	wg.Go(func() { read(&dev, devenv, "src/modules/", 0) })
	wg.Wait()

	for i, s := range nixos {
		report("NixOS", renamed.NixOSStates[i], s, *verbose && i == len(nixos)-1)
	}
	for i, s := range home {
		report("Home Manager", renamed.HomeManagerStates[i], s, *verbose && i == len(home)-1)
	}
	lines := append(table("n", nixos, append(slices.Clone(home), darwin, dev)),
		table("h", home, append(slices.Clone(nixos), darwin, dev))...)
	slices.Sort(lines)
	var out bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	io.WriteString(gz, strings.Join(lines, ""))
	gz.Close()
	if err := os.WriteFile("table.txt.gz", out.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
}

func report(system string, at renamed.State, s source, verbose bool) {
	log.Printf("%s %s: read %d options, kept %d, skipped %d calls", system, cmp.Or(at.Release, at.Date), s.read, len(s.shims), len(s.skipped))
	if verbose {
		for _, call := range s.skipped {
			log.Print("  ", call)
		}
	}
}

// table returns a line for every change of an option's kind between states:
//
//	path, system and state number, kind, text
//
// The kind is a capital letter when another system may have the same option.
func table(system string, states, others []source) []string {
	// taken holds the paths other systems use and the groups those are in, true
	// for an option they declare.
	taken := map[string]bool{}
	for _, other := range others {
		for path, declared := range other.options {
			taken[path] = taken[path] || declared
			for i, c := range path {
				if c == '.' {
					taken[path[:i]] = taken[path[:i]]
				}
			}
		}
	}
	shared := func(path string) bool {
		if _, ok := taken[path]; ok {
			return true
		}
		// Inside another system's option. A group as wide as services does not count.
		for i, c := range path {
			if c == '.' && strings.Contains(path[:i], ".") && taken[path[:i]] {
				return true
			}
		}
		return false
	}
	var lines []string
	last := map[string]shim{}
	for i, state := range states {
		emit := func(path string, s shim) {
			if last[path] == s {
				return
			}
			last[path] = s
			kind := "-"
			if s.kind != "" {
				kind = map[string]string{"rename": "r", "change": "c", "remove": "x"}[s.kind]
			}
			if shared(path) {
				kind = strings.ToUpper(kind)
			}
			lines = append(lines, fmt.Sprintf("%s\t%s%d\t%s\t%s\n", path, system, i+1, kind, s.text))
		}
		for path, s := range state.shims {
			emit(path, s)
		}
		for path := range last {
			if _, ok := state.shims[path]; !ok {
				emit(path, shim{})
			}
		}
	}
	return lines
}

var oldestPattern = regexp.MustCompile(`(?m)^\s*oldestSupportedRelease\s*=\s*(?:#.*\s*)*(\d+)\s*;`)

// fetch reads the modules below dir in repo, given as owner/name/revision. An
// oldest of 0 takes the oldest supported release from the repository itself.
func fetch(repo, dir string, oldest int) (source, error) {
	name, rev := repo[:strings.LastIndexByte(repo, '/')], repo[strings.LastIndexByte(repo, '/')+1:]
	resp, err := http.Get("https://codeload.github.com/" + name + "/tar.gz/" + rev)
	if err != nil {
		return source{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return source{}, errors.New(resp.Status)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return source{}, err
	}
	files := map[string][]byte{}
	for archive := tar.NewReader(gz); ; {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return source{}, err
		}
		_, path, _ := strings.Cut(header.Name, "/")
		if header.Typeflag != tar.TypeReg || !strings.HasSuffix(path, ".nix") ||
			!strings.HasPrefix(path, dir) && path != "lib/trivial.nix" {
			continue
		}
		if files[path], err = io.ReadAll(archive); err != nil {
			return source{}, err
		}
	}
	if m := oldestPattern.FindSubmatch(files["lib/trivial.nix"]); m != nil && oldest == 0 {
		oldest, _ = strconv.Atoi(string(m[1]))
	}
	out := source{shims: map[string]shim{}, options: map[string]bool{}, oldest: oldest}
	for _, path := range sortedKeys(files) {
		if !strings.HasPrefix(path, dir) {
			continue
		}
		shims, skipped := readShims(files[path], oldest)
		for _, s := range shims {
			out.options[s.from] = out.options[s.from]
			if root, _, nested := strings.Cut(s.from, "."); nested && !submodules[root] {
				s.text = shorten(s.text)
				out.shims[s.from] = s
			}
		}
		out.read += len(shims)
		for _, call := range skipped {
			out.skipped = append(out.skipped, path+":"+call)
		}
		for option, declared := range readOptions(files[path]) {
			out.options[option] = out.options[option] || declared
		}
	}
	return out, nil
}

// shorten cuts long advice after a word.
func shorten(s string) string {
	if len(s) <= maxAdvice {
		return s
	}
	return s[:strings.LastIndexByte(s[:maxAdvice], ' ')] + " ..."
}
