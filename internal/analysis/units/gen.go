//go:build ignore

// gen writes known.txt, the units that a checkout of nixpkgs defines or names. nixls
// itself only reads the result.
//
//	go run gen.go path/to/nixpkgs
//
// A name in the table is never reported as a mistake, so one too many does no harm.
package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// named finds names in comments, scripts and longer strings too. Words before .path,
// .target and the like are mostly attributes, so those count only as a whole string.
var named = regexp.MustCompile(`[A-Za-z0-9@_:\\-][A-Za-z0-9@_:.\\-]*\.(?:service|socket|timer)\b|"[A-Za-z0-9@_:.\\-]+\.(?:target|path|mount|automount|slice)"`)

func main() {
	if len(os.Args) != 2 {
		fatal(fmt.Errorf("usage: go run gen.go path/to/nixpkgs"))
	}
	known := map[string]bool{}
	for _, dir := range []string{"nixos", "pkgs"} {
		err := filepath.WalkDir(filepath.Join(os.Args[1], dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() || filepath.Ext(path) != ".nix" {
				return err
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, name := range named.FindAllString(string(content), -1) {
				known[strings.Trim(name, `"`)] = true
			}
			if len(content) > 1<<20 || !units.MayHave(content) {
				return nil
			}
			tree, err := syntax.Parse(content)
			if err != nil {
				return err
			}
			for _, def := range units.Extract(tree, scopes.Analyze(tree)).Defs {
				known[def.Unit()] = true
			}
			return nil
		})
		if err != nil {
			fatal(err)
		}
	}
	out, err := os.Create("known.txt")
	if err != nil {
		fatal(err)
	}
	w := bufio.NewWriter(out)
	for _, name := range slices.Sorted(maps.Keys(known)) {
		if _, _, ok := units.Split(name); ok {
			fmt.Fprintln(w, name)
		}
	}
	if err := w.Flush(); err != nil {
		fatal(err)
	}
	if err := out.Close(); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
