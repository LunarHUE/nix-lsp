package flake

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
)

// fallbackChannel describes projects whose nixpkgs names no channel. Its data is
// a good guess for hover and completion, but not evidence that a name is wrong.
const fallbackChannel = "nixos-unstable"

// channelPattern matches the channels that publish a packages dataset. The first
// group is the release of a nixpkgs-* channel, which has no options dataset.
var channelPattern = regexp.MustCompile(`^(?:nixos-(?:unstable|\d\d\.\d\d)(?:-small)?|nixpkgs-(unstable|\d\d\.\d\d)(?:-darwin)?)$`)

// Channels names the data that describes a project's nixpkgs.
type Channels struct {
	Options, Packages dataset.ID
}

// NixpkgsChannels selects the datasets for the lock's root nixpkgs input. A nil
// lock, or an input that names no channel, selects the fallback as not exact.
func NixpkgsChannels(l *Lock) Channels {
	node, _ := l.Resolve("nixpkgs")
	channel, exact := channelOf(node.Original)
	m := channelPattern.FindStringSubmatch(channel)
	if m == nil {
		id := dataset.ID{Channel: fallbackChannel}
		return Channels{Options: id, Packages: id}
	}
	id := dataset.ID{Channel: channel, Exact: exact}
	if release := m[1]; release != "" {
		return Channels{Options: dataset.ID{Channel: "nixos-" + release}, Packages: id}
	}
	return Channels{Options: id, Packages: id}
}

// InputPackages selects the packages dataset for the input at path, which names an input
// of an input after a slash. It is not ok if the lock does not name a channel for it.
func InputPackages(l *Lock, path string) (id dataset.ID, ok bool) {
	node, _ := l.Resolve(strings.Split(path, "/")...)
	channel, exact := channelOf(node.Original)
	return dataset.ID{Channel: channel, Exact: exact}, channelPattern.MatchString(channel)
}

// Resolve returns the node that the input path leads to from the root, following
// "follows" references. It fails on a missing input or a reference cycle.
func (l *Lock) Resolve(path ...string) (Node, bool) {
	if l == nil {
		return Node{}, false
	}
	key := l.Root
	// Every follows in a sound lock is expanded at most once per input edge, so a
	// walk longer than this is a cycle.
	budget := 1000
	for len(path) > 0 {
		if budget--; budget == 0 || len(path) > 1000 {
			return Node{}, false
		}
		ref, ok := l.Nodes[key].Inputs[path[0]]
		if !ok {
			return Node{}, false
		}
		path = path[1:]
		if ref.Key == "" {
			// A follows path starts again at the root.
			key = l.Root
			path = append(append([]string{}, ref.Follows...), path...)
			continue
		}
		key = ref.Key
	}
	node, ok := l.Nodes[key]
	return node, ok
}

// channelOf returns the channel a flake reference names, or "", and whether the
// source is NixOS's own nixpkgs rather than a fork using the same branch name.
func channelOf(ref *SourceRef) (channel string, official bool) {
	if ref == nil {
		return "", false
	}
	if ref.Ref != "" {
		return ref.Ref, ref.Owner == "" && ref.URL == "" || strings.EqualFold(ref.Owner, "NixOS") ||
			strings.Contains(strings.ToLower(ref.URL), "github.com/nixos/nixpkgs")
	}
	// Channel tarballs: https://channels.nixos.org/<channel>/nixexprs.tar.xz and
	// the older https://nixos.org/channels/<channel>/nixexprs.tar.xz.
	u, err := url.Parse(ref.URL)
	if err != nil {
		return "", false
	}
	path := strings.TrimPrefix(u.Path, "/")
	switch u.Host {
	case "channels.nixos.org":
	case "nixos.org":
		path = strings.TrimPrefix(path, "channels/")
	default:
		return "", false
	}
	channel, _, _ = strings.Cut(path, "/")
	return channel, true
}
