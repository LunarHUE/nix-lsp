package flake

import (
	"fmt"
	"testing"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

func TestShareChannels(t *testing.T) {
	// A lock is "ref@rev"; "" is a missing one.
	parse := func(ref, rev string) *Lock {
		if ref+rev == "" {
			return nil
		}
		lock, err := ParseLock(fmt.Appendf(nil, `{"version":7,"root":"root","nodes":{"root":{"inputs":{"nixpkgs":"n"}},
			"n":{"original":{"type":"github","owner":"NixOS","repo":"nixpkgs","ref":%q},"locked":{"rev":%q}}}}`, ref, rev))
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	exact := func(channel string) dataset.ID { return dataset.ID{Channel: channel, Exact: true} }
	guess := func(channel string) dataset.ID { return dataset.ID{Channel: channel} }
	for _, test := range []struct {
		name          string
		first, second [2]string
		want          Channels // of the second
	}{
		{"other release", [2]string{"nixos-unstable", "a"}, [2]string{"nixos-26.11", "b"}, Channels{exact("nixos-26.11"), exact("nixos-26.11")}},
		{"same channel", [2]string{"nixos-26.11", "a"}, [2]string{"nixos-26.11", "b"}, Channels{exact("nixos-26.11"), exact("nixos-26.11")}},
		{"small channel", [2]string{"nixos-26.11", "a"}, [2]string{"nixos-26.11-small", "b"}, Channels{guess("nixos-26.11"), guess("nixos-26.11")}},
		{"same revision, no channel", [2]string{"nixos-26.11", "a"}, [2]string{"", "a"}, Channels{exact("nixos-26.11"), exact("nixos-26.11")}},
		{"the root knows less", [2]string{"", "a"}, [2]string{"nixos-26.11", "a"}, Channels{exact("nixos-26.11"), exact("nixos-26.11")}},
		{"no lock at the root", [2]string{}, [2]string{"nixos-unstable", "a"}, Channels{exact("nixos-unstable"), exact("nixos-unstable")}},
	} {
		first, second := parse(test.first[0], test.first[1]), parse(test.second[0], test.second[1])
		got := ShareChannels([]*Lock{first, second})
		if got[0] != NixpkgsChannels(first) || got[1] != test.want {
			t.Errorf("%s: %+v, want %+v for the second", test.name, got, test.want)
		}
	}
}
