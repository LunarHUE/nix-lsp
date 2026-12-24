package server

import (
	"strings"
	"sync/atomic"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/flake"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
)

// inputpackages.go picks the package data for a nixpkgs that is not the one of the
// project, such as `inputs.nixpkgs-stable`. The lock says which channel it follows. The
// data is in the pool of the nested flakes, which drops it when nobody asks any more.

// keptLock is a parsed flake.lock.
type keptLock struct {
	content string
	lock    *flake.Lock
}

// lastLock saves parsing the same lock for every request.
var lastLock atomic.Pointer[keptLock]

func parsedLock(content []byte) *flake.Lock {
	if kept := lastLock.Load(); kept != nil && kept.content == string(content) {
		return kept.lock
	}
	lock := readLock(content)
	lastLock.Store(&keptLock{string(content), lock})
	return lock
}

// inputsAt says what the inputs of the flake around path are.
func inputsAt(state *project.State, path string) scopes.Inputs {
	return scopes.Inputs{
		Own: state.IsFlake(path),
		Nixpkgs: func(input string) bool {
			_, ok := inputPackages(state.FlakeOf(path), input)
			return ok
		},
	}
}

// inputPackages returns the data that an input of f needs. The name is a
// scopes.Origin.Input.
func inputPackages(f project.Flake, input string) (dataset.ID, bool) {
	if input == "" || strings.HasPrefix(input, scopes.OtherNixpkgs) {
		return dataset.ID{}, false
	}
	return flake.InputPackages(parsedLock(f.Lock), input)
}
