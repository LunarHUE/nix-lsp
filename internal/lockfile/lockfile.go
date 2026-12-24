// Package lockfile compares two versions of a dependency lock file by what they make
// a package manager download.
package lockfile

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// For returns the lock files that the hash in attr follows from, as groups. The first
// group whose first file exists counts, and all of its files do.
func For(attr string) [][]string {
	switch attr {
	case "vendorHash":
		return [][]string{{"go.mod", "go.sum"}}
	case "npmDepsHash":
		return [][]string{{"npm-shrinkwrap.json"}, {"package-lock.json"}} // npm looks in this order
	case "cargoHash":
		return [][]string{{"Cargo.lock"}}
	}
	return nil
}

// IsLock reports whether a file with that name is a lock file.
func IsLock(name string) bool { return readers[name] != nil }

// readers return what a lock file makes the package manager download, as a set that
// reflect.DeepEqual can compare. They report false for a file they cannot read.
var readers = map[string]func([]byte) (any, bool){
	"go.mod":              goMod,
	"go.sum":              goSum,
	"package-lock.json":   npm,
	"npm-shrinkwrap.json": npm,
	"Cargo.lock":          cargo,
}

// Same reports whether two versions of the lock file called name lead to the same
// dependencies. ok is false when it cannot tell.
func Same(name string, before, after []byte) (same, ok bool) {
	read := readers[name]
	if read == nil || conflicted(before) || conflicted(after) {
		return false, false
	}
	if bytes.Equal(before, after) {
		return true, true
	}
	old, ok := read(before)
	if !ok {
		return false, false
	}
	now, ok := read(after)
	return ok && reflect.DeepEqual(old, now), ok
}

// conflicted reports whether git left the marks of a conflict in the file. A stash can
// do that outside a merge.
func conflicted(content []byte) bool {
	mark := []byte("<<<<<<< ")
	return bytes.HasPrefix(content, mark) || bytes.Contains(content, append([]byte("\n"), mark...))
}

// goMod returns the require, replace and exclude entries.
func goMod(content []byte) (any, bool) {
	entries := map[string]bool{}
	block := ""
	for line := range strings.Lines(string(content)) {
		line, _, _ = strings.Cut(line, "//")
		opens := strings.HasSuffix(strings.TrimSpace(line), "(")
		words := strings.Fields(strings.TrimSuffix(strings.TrimSpace(line), "("))
		for i := range words {
			words[i] = strings.Trim(words[i], "\"`")
		}
		switch {
		case len(words) == 0:
			continue
		case words[0] == ")":
			block = ""
			continue
		case opens:
			block = words[0]
			continue
		case block != "":
			words = slices.Insert(words, 0, block)
		}
		switch words[0] {
		case "require", "replace", "exclude":
			entries[strings.Join(words, " ")] = true
		}
	}
	return entries, true
}

// goSum returns the lines about whole modules. A `/go.mod` line only helps to choose the
// versions.
func goSum(content []byte) (any, bool) {
	entries := map[string]bool{}
	for line := range strings.Lines(string(content)) {
		words := strings.Fields(line)
		if len(words) == 3 && !strings.HasSuffix(words[1], "/go.mod") {
			entries[strings.Join(words, " ")] = true
		}
	}
	return entries, true
}

// npm returns the packages without what the project says about itself. The first
// version of the format has none.
func npm(content []byte) (any, bool) {
	var lock struct {
		Packages map[string]map[string]any `json:"packages"`
	}
	if json.Unmarshal(content, &lock) != nil || lock.Packages == nil {
		return nil, false
	}
	maps.DeleteFunc(lock.Packages[""], func(key string, _ any) bool {
		return key == "name" || key == "version" || key == "scripts"
	})
	return lock.Packages, true
}

// cargo returns the packages that have a source, which those of the project lack. One
// from git has no checksum, but its source names the commit.
func cargo(content []byte) (any, bool) {
	entries := map[[4]string]bool{}
	var entry [4]string
	inPackage := false
	end := func() {
		if entry[2] != "" {
			entries[entry] = true
		}
		entry = [4]string{}
	}
	for line := range strings.Lines(string(content)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			end()
			inPackage = line == "[[package]]"
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		if i := slices.Index([]string{"name", "version", "source", "checksum"}, strings.TrimSpace(key)); i >= 0 && inPackage {
			entry[i] = strings.TrimSpace(value)
		}
	}
	end()
	return entries, true
}
