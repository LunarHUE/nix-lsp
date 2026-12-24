package flake

import (
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

func exact(channel string) dataset.ID   { return dataset.ID{Channel: channel, Exact: true} }
func guessed(channel string) dataset.ID { return dataset.ID{Channel: channel} }

// channelsFor parses a lock whose root nixpkgs input has the given original ref.
func channelsFor(t *testing.T, original string) Channels {
	t.Helper()
	return channelsOf(t, `{"root":"root","version":7,"nodes":{
		"root":{"inputs":{"nixpkgs":"n"}},"n":{"original":`+original+`}}}`)
}

func channelsOf(t *testing.T, lock string) Channels {
	t.Helper()
	l, err := ParseLock([]byte(lock))
	if err != nil {
		t.Fatal(err)
	}
	return NixpkgsChannels(l)
}

func github(ref string) string {
	return `{"type":"github","owner":"NixOS","repo":"nixpkgs","ref":"` + ref + `"}`
}

func checkChannels(t *testing.T, got Channels, options, packages dataset.ID) {
	t.Helper()
	if want := (Channels{Options: options, Packages: packages}); got != want {
		t.Errorf("channels = %+v, want %+v", got, want)
	}
}

func TestChannelRelease(t *testing.T) {
	for _, c := range []string{"nixos-25.05", "nixos-unstable"} {
		checkChannels(t, channelsFor(t, github(c)), exact(c), exact(c))
	}
	indirect := `{"type":"indirect","id":"nixpkgs","ref":"nixos-25.05"}`
	checkChannels(t, channelsFor(t, indirect), exact("nixos-25.05"), exact("nixos-25.05"))
	git := `{"type":"git","url":"https://github.com/NixOS/nixpkgs","ref":"nixos-25.05"}`
	checkChannels(t, channelsFor(t, git), exact("nixos-25.05"), exact("nixos-25.05"))
}

func TestChannelSmallKept(t *testing.T) {
	for _, c := range []string{"nixos-25.05-small", "nixos-unstable-small"} {
		checkChannels(t, channelsFor(t, github(c)), exact(c), exact(c))
	}
}

// The nixpkgs-* channels publish packages but no options.
func TestChannelNixpkgsHasNoOptions(t *testing.T) {
	checkChannels(t, channelsFor(t, github("nixpkgs-unstable")), guessed("nixos-unstable"), exact("nixpkgs-unstable"))
	checkChannels(t, channelsFor(t, github("nixpkgs-25.05-darwin")), guessed("nixos-25.05"), exact("nixpkgs-25.05-darwin"))
}

func TestChannelTarballURL(t *testing.T) {
	for _, url := range []string{
		"https://channels.nixos.org/nixos-25.05/nixexprs.tar.xz",
		"https://channels.nixos.org/nixos-25.05/nixexprs.tar.zst",
		"https://nixos.org/channels/nixos-25.05/nixexprs.tar.xz",
	} {
		got := channelsFor(t, `{"type":"tarball","url":"`+url+`"}`)
		checkChannels(t, got, exact("nixos-25.05"), exact("nixos-25.05"))
	}
	got := channelsFor(t, `{"type":"tarball","url":"https://example.org/nixos-25.05/nixexprs.tar.xz"}`)
	checkChannels(t, got, guessed("nixos-unstable"), guessed("nixos-unstable"))
}

func TestChannelUnmappedNotExact(t *testing.T) {
	want := guessed("nixos-unstable")
	for _, ref := range []string{"", "master", "main", "release-25.05", "nixos-..", "nixos-25.05/../x", "staging"} {
		checkChannels(t, channelsFor(t, github(ref)), want, want)
	}
	checkChannels(t, NixpkgsChannels(nil), want, want)
	checkChannels(t, channelsOf(t, `{"root":"root","nodes":{"root":{}}}`), want, want)
	checkChannels(t, channelsOf(t, `{"root":"root","nodes":{"root":{"inputs":{"nixpkgs":"gone"}}}}`), want, want)

	// A fork's branch starts from the channel but may add or drop packages.
	fork := `{"type":"github","owner":"someone","repo":"nixpkgs","ref":"nixos-25.05"}`
	checkChannels(t, channelsFor(t, fork), guessed("nixos-25.05"), guessed("nixos-25.05"))
}

func TestChannelFollowsResolved(t *testing.T) {
	got := channelsOf(t, `{"root":"root","nodes":{
		"root":{"inputs":{"nixpkgs":["infra","deep","nixpkgs"],"infra":"infra","base":"base"}},
		"infra":{"inputs":{"deep":["base"]}},
		"base":{"inputs":{"nixpkgs":"n"}},
		"n":{"original":`+github("nixos-25.05")+`}}}`)
	checkChannels(t, got, exact("nixos-25.05"), exact("nixos-25.05"))
}

func TestChannelFollowsCycle(t *testing.T) {
	want := guessed("nixos-unstable")
	for _, inputs := range []string{
		`{"nixpkgs":["nixpkgs"]}`,
		`{"nixpkgs":["other"],"other":["nixpkgs"]}`,
		`{"nixpkgs":["nixpkgs","nixpkgs"]}`,
	} {
		got := channelsOf(t, `{"root":"root","nodes":{"root":{"inputs":`+inputs+`}}}`)
		checkChannels(t, got, want, want)
	}
}

func TestInputPackages(t *testing.T) {
	lock, err := ParseLock([]byte(`{"root":"root","version":7,"nodes":{
		"root":{"inputs":{"nixpkgs":"n","stable":"s","pinned":"p","home":"h"}},
		"h":{"inputs":{"nixpkgs":["stable"]}},
		"n":{"original":` + github("nixos-unstable") + `},
		"s":{"original":` + github("nixos-25.05") + `},
		"p":{"original":` + github("0123456789012345678901234567890123456789") + `}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]dataset.ID{"nixpkgs": exact("nixos-unstable"), "stable": exact("nixos-25.05"), "home/nixpkgs": exact("nixos-25.05")} {
		if got, ok := InputPackages(lock, path); !ok || got != want {
			t.Errorf("%s = %+v %v, want %+v", path, got, ok, want)
		}
	}
	for _, path := range []string{"pinned", "home", "missing", "home/missing"} {
		if got, ok := InputPackages(lock, path); ok {
			t.Errorf("%s = %+v, want nothing", path, got)
		}
	}
}
