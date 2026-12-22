// Package nixpkgs finds definitions in a nixpkgs source tree on disk: the file of
// a package, a library function or a NixOS option. It reads and parses the files
// one question needs, evaluates nothing, and keeps none of them.
//
// Every answer is a file inside the tree and a range in it. The zero range stands
// for the file as a whole. An answer that would need evaluation is no answer.
package nixpkgs

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/textpos"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// maxFile bounds the files that are read. The largest package list that a person
// edits is about 1 MB; Haskell's generated one is 16 MB and is left out.
const maxFile = 4 << 20

// Source is a nixpkgs tree. It holds no file content and is safe for concurrent
// use.
type Source struct{ root string }

// Open returns the nixpkgs tree at root, or false if root is not one.
func Open(root string) (*Source, bool) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, false
	}
	if real, err = filepath.Abs(real); err != nil {
		return nil, false
	}
	s := &Source{root: real}
	for _, file := range []string{allPackages, libDefault} {
		if _, ok := s.locate(file); !ok {
			return nil, false
		}
	}
	return s, true
}

// locate returns the real path of a file named by its slash-separated path in the
// tree, or of the default.nix in a directory. It fails for anything that is not a
// regular file inside the tree or is larger than maxFile.
func (s *Source) locate(name string) (string, bool) {
	file := filepath.Join(s.root, filepath.FromSlash(name))
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = filepath.Join(file, "default.nix")
	}
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", false
	}
	if rel, err := filepath.Rel(s.root, file); err != nil || !filepath.IsLocal(rel) {
		return "", false
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxFile {
		return "", false
	}
	return file, true
}

// read returns the real path and content of a file in the tree.
func (s *Source) read(name string) (file string, src []byte, ok bool) {
	if file, ok = s.locate(name); !ok {
		return "", nil, false
	}
	src, err := vfs.ReadRegular(file)
	return file, src, err == nil
}

// whole returns the answer that is a file and no place in it.
func (s *Source) whole(name string) (string, syntax.Range, bool) {
	file, ok := s.locate(name)
	return file, syntax.Range{}, ok
}

// resolve returns the path in the tree that a path literal in file names. File is
// a real path from locate.
func (s *Source) resolve(file string, literal syntax.Node) (string, bool) {
	text := literal.Text()
	if literal.Kind() != "path_expression" || strings.Contains(text, "${") || !strings.HasPrefix(text, ".") {
		return "", false
	}
	rel, err := filepath.Rel(s.root, filepath.Dir(file))
	if err != nil {
		return "", false
	}
	name := path.Join(filepath.ToSlash(rel), text)
	return name, filepath.IsLocal(filepath.FromSlash(name))
}

func rangeOf(src []byte, at span) syntax.Range {
	return textpos.NewIndex(src).RangeAt(at.start, at.end)
}
