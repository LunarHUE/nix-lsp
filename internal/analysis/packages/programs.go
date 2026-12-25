package packages

import (
	"cmp"
	_ "embed"
	"slices"
	"strings"
	"sync"
)

// programList lists every program of some common packages, one package per line, as they
// are in several releases of nixpkgs. programs.py writes it.
//
//go:embed programs.txt
var programList string

// Programs are the names in the bin folder of a package.
type Programs struct {
	always, sometimes []string // sorted
}

// Has reports whether the package has a program in every release, and in any of them.
func (p *Programs) Has(name string) (always, sometimes bool) {
	if _, ok := slices.BinarySearch(p.always, name); ok {
		return true, true
	}
	_, ok := slices.BinarySearch(p.sometimes, name)
	return false, ok
}

// Each calls f for each program that the package has in any release.
func (p *Programs) Each(f func(name string)) {
	for _, names := range [][]string{p.always, p.sometimes} {
		for _, name := range names {
			f(name)
		}
	}
}

// programTable has the list by package. Most sessions never need it.
var programTable = sync.OnceValue(func() map[string]*Programs {
	table := map[string]*Programs{}
	for line := range strings.Lines(programList) {
		if line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		p := &Programs{}
		for _, name := range fields[1:] {
			if name, ok := strings.CutPrefix(name, "~"); ok {
				p.sometimes = append(p.sometimes, name)
			} else {
				p.always = append(p.always, name)
			}
		}
		table[fields[0]] = p
	}
	return table
})

// ProgramsOf returns the complete list of the programs of a package, or nil if nixls does
// not know it.
func ProgramsOf(attr string) *Programs { return programTable()[attr] }

// maxProviders is how many packages Providers names.
const maxProviders = 2

// Providers returns packages that have a program in every release, the most fitting first.
func Providers(program string) []string {
	var found []string
	for attr, p := range programTable() {
		// Nobody means toybox, which has a bit of everything, and the parts of unixtools
		// are links into the others. libuuid is a build of util-linux for other packages.
		if always, _ := p.Has(program); always && attr != "toybox" && attr != "libuuid" && !strings.Contains(attr, ".") {
			found = append(found, attr)
		}
	}
	slices.SortFunc(found, func(a, b string) int {
		if a == program || b == program {
			return cmp.Compare(btoi(b == program), btoi(a == program))
		}
		return cmp.Or(cmp.Compare(len(programTable()[a].always), len(programTable()[b].always)), cmp.Compare(len(a), len(b)), strings.Compare(a, b))
	})
	// A variant such as gitMinimal says no more than git.
	for i := 0; i < len(found); i++ {
		found = slices.DeleteFunc(found, func(attr string) bool {
			return attr != found[i] && strings.HasPrefix(attr, found[i])
		})
	}
	return found[:min(len(found), maxProviders)]
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
