// Package dialect knows which language each Nix, Lix and Determinate Nix release
// accepts: its builtins, its experimental features and its syntax.
//
// The facts are in table.txt, which gen.go writes by asking the real binaries, and
// in determinate.txt.
package dialect

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Implementation is one of the programs that evaluate Nix code.
type Implementation string

const (
	Nix         Implementation = "Nix"
	Lix         Implementation = "Lix"
	Determinate Implementation = "Determinate Nix"
)

// Version is a release without its patch number.
type Version struct{ Major, Minor int }

func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

func (v Version) less(o Version) bool {
	return v.Major < o.Major || v.Major == o.Major && v.Minor < o.Minor
}

// Dialect is one language to analyze files in. It is immutable and comparable.
// The zero value is the guess used when nothing is known: it has everything any
// release has, and nothing is reported against it.
type Dialect struct {
	impl    Implementation
	version Version
	// base is the upstream version of a Determinate Nix, and version otherwise.
	base Version
	// features and deprecated are sorted, with a space around each name.
	features, deprecated string
	// featuresKnown is false when only the version is known.
	featuresKnown bool
}

// Known reports whether the dialect was set or detected, and so whether
// diagnostics may be based on it.
func (d Dialect) Known() bool { return d.impl != "" }

// Implementation is the program, or "" for a guess.
func (d Dialect) Implementation() Implementation { return d.impl }

// IsFeature reports whether any release has an experimental feature of this name.
func IsFeature(name string) bool { return len(table().features[name]) > 0 }

// Name is what to call the dialect in a message, such as "Nix 2.18".
func (d Dialect) Name() string {
	if !d.Known() {
		return "Nix"
	}
	return string(d.impl) + " " + d.version.String()
}

// Parse reads a version setting such as "2.18", "nix-2.18.9", "lix-2.91" or
// "determinate-3.11". The result has no features until WithFeatures.
func Parse(setting string) (Dialect, error) {
	impl, number := Nix, strings.ToLower(strings.TrimSpace(setting))
	for prefix, named := range map[string]Implementation{"nix": Nix, "lix": Lix, "determinate": Determinate} {
		if rest, ok := strings.CutPrefix(number, prefix); ok {
			impl, number = named, strings.TrimLeft(rest, "- ")
			break
		}
	}
	version, ok := parseVersion(number)
	if !ok {
		return Dialect{}, fmt.Errorf("%q is not a Nix version. Use one like \"2.18\", \"lix-2.91\", \"determinate-3.11\" or \"auto\"", setting)
	}
	d := Dialect{impl: impl, version: version, base: version}
	if impl == Determinate {
		d.base = table().determinateBase(version)
	}
	return d, nil
}

// parseVersion reads the start of a string such as "2.18.9pre2024".
func parseVersion(s string) (Version, bool) {
	major, rest, ok := strings.Cut(s, ".")
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end < len(rest) && rest[end] != '.' && !strings.HasPrefix(rest[end:], "pre") && rest[end] != '-' {
		return Version{}, false
	}
	a, err := strconv.Atoi(major)
	b, err2 := strconv.Atoi(rest[:end])
	return Version{a, b}, ok && err == nil && err2 == nil
}

// ParseVersionOutput reads the first line of `nix --version`:
//
//	nix (Nix) 2.18.9
//	nix (Lix, like Nix) 2.91.3
//	nix (Determinate Nix 3.11.0) 2.31.1
func ParseVersionOutput(output string) (Dialect, bool) {
	line, _, _ := strings.Cut(output, "\n")
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "nix (")
	name, number, ok2 := strings.Cut(rest, ") ")
	version, ok3 := parseVersion(number)
	if !ok || !ok2 || !ok3 {
		return Dialect{}, false
	}
	d := Dialect{impl: Nix, version: version, base: version}
	if strings.HasPrefix(name, "Lix") {
		d.impl = Lix
	} else if own, ok := strings.CutPrefix(name, "Determinate Nix"); ok {
		own, ok := parseVersion(strings.TrimSpace(own))
		if !ok {
			return Dialect{}, false
		}
		d.impl, d.version = Determinate, own
	}
	return d, true
}

// WithFeatures returns d with exactly these experimental features on, and Lix's
// deprecated features.
func (d Dialect) WithFeatures(features, deprecated []string) Dialect {
	d.featuresKnown = true
	d.features, d.deprecated = pack(features), pack(deprecated)
	return d
}

// WithFeaturesOf returns d with the features that are on in o.
func (d Dialect) WithFeaturesOf(o Dialect) Dialect {
	d.featuresKnown, d.features, d.deprecated = o.featuresKnown, o.features, o.deprecated
	return d
}

// AddFeatures returns d with more experimental features on.
func (d Dialect) AddFeatures(features []string) Dialect {
	d.features = pack(append(strings.Fields(d.features), features...))
	return d
}

func pack(names []string) string {
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return ""
	}
	return " " + strings.Join(names, " ") + " "
}

// Enabled reports whether an experimental feature is on.
func (d Dialect) Enabled(feature string) bool {
	if d.impl == Determinate && (feature == "flakes" || feature == "nix-command") {
		return true
	}
	return strings.Contains(d.features, " "+feature+" ")
}

// Flakes reports whether flakes work, and why not. A guess has flakes.
func (d Dialect) Flakes() Verdict {
	if !d.Known() || d.Enabled("flakes") {
		return Verdict{}
	}
	return d.judge(table().features["flakes"].withCondition("flakes"))
}

// selfAttributes is when `inputs.self.submodules` and `inputs.self.lfs` came. No
// binary was asked: it is from the release notes of Nix 2.27 and the feature list
// of Lix 2.94.
var selfAttributes = parseSpans("lix 2.94- flake-self-attrs;nix 2.27-")

// SelfAttributes says whether a flake can set attributes of inputs.self.
func (d Dialect) SelfAttributes() Verdict { return d.judge(selfAttributes) }
