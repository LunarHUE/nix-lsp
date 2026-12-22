package flake

import (
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

// ShareChannels selects the datasets for the locks of one workspace, so that those
// on one revision or release of nixpkgs share them. The first lock gets what
// NixpkgsChannels selects. A later one on the same release but on another channel,
// such as nixos-26.11-small beside nixos-26.11, gets the data of the first as not
// exact, since the two can differ by some days. A lock may be nil.
func ShareChannels(locks []*Lock) []Channels {
	out := make([]Channels, len(locks))
	revisions := map[string]Channels{}
	options, packages := map[string]string{}, map[string]string{}
	for i, lock := range locks {
		c := NixpkgsChannels(lock)
		revision := ""
		if node, ok := lock.Resolve("nixpkgs"); ok && node.Locked != nil {
			revision = node.Locked.Rev
		}
		// A lock that names a channel knows more than one that has only the revision.
		if same, ok := revisions[revision]; ok && revision != "" && (same.Packages.Exact || !c.Packages.Exact) {
			out[i] = same
			continue
		}
		c.Options, c.Packages = share(options, c.Options), share(packages, c.Packages)
		out[i], revisions[revision] = c, c
	}
	return out
}

// share returns the data to use for id. channels has the channel in use for each
// release.
func share(channels map[string]string, id dataset.ID) dataset.ID {
	release := strings.TrimPrefix(strings.TrimPrefix(id.Channel, "nixos-"), "nixpkgs-")
	release = strings.TrimSuffix(strings.TrimSuffix(release, "-small"), "-darwin")
	used, ok := channels[release]
	if !ok {
		channels[release] = id.Channel
		return id
	}
	return dataset.ID{Channel: used, Exact: id.Exact && used == id.Channel}
}
