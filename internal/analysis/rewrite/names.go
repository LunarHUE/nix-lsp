package rewrite

import (
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/dialect"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/libdoc"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Answer says whether an attribute exists.
type Answer int

const (
	Unknown Answer = iota
	Yes
	No
)

// Names knows the attributes of the environments of withs.
type Names interface {
	// Has reports whether the value of env has an attribute called name. No must be
	// certain, because the name is then left to the next with.
	Has(env syntax.Node, name string) Answer
}

// Known answers for `builtins`, nixpkgs' `lib` and its package set.
type Known struct {
	File *scopes.File
	// Packages returns the downloaded package data, or nil. It is asked only about
	// a name that the built-in list lacks, and may be nil itself.
	Packages func() *packages.Index
}

// Has implements Names. It never says No for a package set, which an overlay may
// extend, nor for lib, which differs between releases.
func (k Known) Has(env syntax.Node, name string) Answer {
	if path, ok := k.File.LibPath(env); ok {
		if _, ok := libdoc.Lookup(append(slices.Clip(path), name)); ok {
			return Yes
		}
		return Unknown
	}
	switch from := k.File.Origin(env); from.Kind {
	case scopes.OriginGlobal:
		if from.Name != "builtins" {
			return Unknown
		}
		b, exists := dialect.LookupBuiltin(name)
		switch {
		case exists && k.File.Dialect.Builtin(b).OK():
			return Yes
		case !exists && !k.File.Dialect.Newer():
			return No
		}
	case scopes.OriginPackages:
		if len(from.Rest) == 0 && packages.Known(name) {
			return Yes
		}
		if k.Packages == nil {
			return Unknown
		}
		if _, ok := k.Packages().Lookup(append(slices.Clip(from.Rest), name)); ok {
			return Yes
		}
	}
	return Unknown
}
