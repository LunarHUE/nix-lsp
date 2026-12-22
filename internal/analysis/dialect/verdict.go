package dialect

import (
	"slices"
	"strings"
)

// Verdict says whether a dialect has something. The zero value says it does.
type Verdict struct {
	// Reason completes "X ..." when the dialect lacks X, such as
	// "needs Nix 2.23 or later, and this is Nix 2.18".
	Reason string
	// Feature is the experimental feature that would allow it, if one would.
	Feature string
}

// OK reports whether the dialect has it, or is not known to lack it.
func (v Verdict) OK() bool { return v.Reason == "" }

// Global looks up a name used without `builtins.`. ok is false when no release
// has it. The verdict says whether this dialect does.
func (d Dialect) Global(name string) (b *Builtin, v Verdict, ok bool) {
	b, ok = lookupGlobal(name)
	if !ok {
		return nil, Verdict{}, false
	}
	return b, d.Builtin(b), true
}

// Builtin says whether the dialect has b.
func (d Dialect) Builtin(b *Builtin) Verdict { return d.judge(b.spans) }

// Syntax names one piece of syntax that releases disagree on.
type Syntax string

const (
	Pipe              Syntax = "pipe"
	PipeMix           Syntax = "pipe-mix"
	PathInterpolation Syntax = "path-interpolation"
	URLLiteral        Syntax = "url-literal"
	AncientLet        Syntax = "ancient-let"
	Overrides         Syntax = "overrides"
	CRLFString        Syntax = "crlf-string"
)

// Syntax says whether the dialect accepts s.
func (d Dialect) Syntax(s Syntax) Verdict { return d.judge(table().syntax[string(s)]) }

// Newer reports whether d is a release after the ones in the table, so that what
// it has is partly unknown.
func (d Dialect) Newer() bool {
	impl := d.impl
	if impl == Determinate {
		impl = Nix
	}
	return table().newest[impl].less(d.base)
}

func (d Dialect) judge(all spans) Verdict {
	if !d.Known() {
		return Verdict{}
	}
	impl, version := d.impl, d.version
	if impl == Determinate && !slices.ContainsFunc(all, func(s span) bool { return s.impl == Determinate }) {
		impl, version = Nix, d.base
	}
	own := slices.DeleteFunc(slices.Clone(all), func(s span) bool { return s.impl != impl })
	t := table()
	if oldest := t.oldest[impl]; version.less(oldest) {
		// Nothing is recorded that far back.
		return Verdict{}
	}
	for _, s := range own {
		if version.less(s.from) || s.to != (Version{}) && s.to.less(version) {
			continue
		}
		return d.condition(s.condition)
	}
	// A release after the table may have anything.
	if newest, ok := t.newest[impl]; ok && newest.less(version) {
		return Verdict{}
	}
	this := ", and this is " + d.Name()
	for _, s := range own {
		if version.less(s.from) {
			return Verdict{Reason: "needs " + string(impl) + " " + s.from.String() + " or later" + this}
		}
	}
	if len(own) > 0 {
		return Verdict{Reason: "was removed after " + string(impl) + " " + own[len(own)-1].to.String() + this}
	}
	var others []string
	for _, s := range all {
		if !slices.Contains(others, string(s.impl)) {
			others = append(others, string(s.impl))
		}
	}
	return Verdict{Reason: "exists only in " + strings.Join(others, " and ") + this}
}

func (d Dialect) condition(condition string) Verdict {
	if condition == "" || !d.featuresKnown {
		return Verdict{}
	}
	if feature, ok := strings.CutPrefix(condition, "!"); ok {
		if !d.Enabled(feature) {
			return Verdict{}
		}
		return Verdict{Reason: "is turned off by the experimental feature '" + feature + "'"}
	}
	if feature, ok := strings.CutPrefix(condition, "~"); ok {
		if strings.Contains(d.deprecated, " "+feature+" ") {
			return Verdict{}
		}
		return Verdict{Reason: "is deprecated and needs the setting 'extra-deprecated-features = " + feature + "' in " + d.Name()}
	}
	features := strings.Split(condition, "|")
	if slices.ContainsFunc(features, d.Enabled) {
		return Verdict{}
	}
	return Verdict{
		Feature: features[0],
		Reason:  "needs the experimental feature '" + features[0] + "', which is off in " + d.Name(),
	}
}

// Requirements lists what b needs in each implementation, for people to read. It
// is empty for a builtin that every release in the table has.
func (b *Builtin) Requirements() string {
	var out []string
	for _, impl := range []Implementation{Nix, Lix, Determinate} {
		own := slices.DeleteFunc(slices.Clone(b.spans), func(s span) bool { return s.impl != impl })
		if len(own) == 0 {
			continue
		}
		first, last := own[0], own[len(own)-1]
		text := string(impl)
		switch {
		case first.from == last.to:
			text += " " + last.to.String()
		case last.to != (Version{}):
			text += " " + first.from.String() + " to " + last.to.String()
		case first.from != table().oldest[impl]:
			text += " " + first.from.String() + " or later"
		}
		if last.condition != "" {
			text += " with the experimental feature '" + strings.ReplaceAll(last.condition, "|", "' or '") + "'"
		}
		out = append(out, text)
	}
	if strings.Join(out, ", ") == "Nix, Lix" {
		return ""
	}
	return strings.Join(out, ", ")
}
