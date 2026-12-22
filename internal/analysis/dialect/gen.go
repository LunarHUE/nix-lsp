//go:build ignore

// gen writes table.txt from the Nix and Lix binaries listed in versions.txt.
//
//	go run gen.go > table.txt.new && mv table.txt.new table.txt
//
// It asks each binary three things: which builtins exist with and without each
// experimental feature, which of them need no `builtins.`, and which of the
// samples below parse. Documentation comes from the newest binary that has the
// builtin. Every binary runs with its own empty configuration and state
// directory, and only on the expressions in this file.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// samples holds one expression per syntax difference the server reports.
var samples = []struct{ name, src string }{
	{"pipe", "1 |> (x: x)"},
	{"pipe-mix", "1 |> (x: x) <| 1"},
	{"path-interpolation", "x: ./a${x}"},
	{"url-literal", "https://example.org/x"},
	{"ancient-let", "let { body = 1; }"},
	{"overrides", "rec { a = 1; __overrides = { }; }"},
	{"crlf-string", "\"a\r\nb\""},
}

// oldFeatures are features that were gone before `nix __dump-xp-features` came.
var oldFeatures = []string{"ca-references"}

type version struct {
	impl, minor, path string
	features          []string          // experimental features it knows
	states            map[string]string // "b name" or "s name" to a condition
	plain             map[string]bool   // builtins that need no prefix
	docs              map[string]doc
	featureDocs       map[string]string
}

type doc struct {
	Args    []string `json:"args"`
	Arity   *int     `json:"arity"`
	Doc     string   `json:"doc"`
	Feature string   `json:"experimental-feature"`
}

func main() {
	versions := readVersions("versions.txt")
	parallel(versions, (*version).dump)
	candidates := slices.Clone(oldFeatures)
	for _, v := range versions {
		for name := range v.featureDocs {
			candidates = append(candidates, name)
		}
	}
	slices.Sort(candidates)
	candidates = slices.Compact(candidates)
	parallel(versions, func(v *version) { v.findFeatures(candidates) })
	// Nix 2.4 does not warn about unknown features, so it seems to know them all.
	// It has those of 2.5, and the ones 2.5 dropped.
	for i, v := range versions {
		if v.impl == "nix" && v.minor == "2.4" {
			v.features = append(slices.Clone(oldFeatures), versions[i+1].features...)
		}
	}
	// Old versions list a builtin that then refuses to run. Any name some version
	// hides behind a feature is called to find those.
	parallel(versions, (*version).findBuiltins)
	gated := map[string]bool{}
	for _, v := range versions {
		for key, state := range v.states {
			if state != "" {
				gated[strings.TrimPrefix(key, "b ")] = true
			}
		}
		for name, d := range v.docs {
			if d.Feature != "" {
				gated[name] = true
			}
		}
	}
	parallel(versions, func(v *version) { v.callGated(gated); v.findSyntax() })
	write(versions)
}

func parallel(versions []*version, do func(*version)) {
	start := time.Now()
	defer func() { fmt.Fprintln(os.Stderr, "phase took", time.Since(start).Round(time.Millisecond)) }()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 3)
	for _, v := range versions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			do(v)
			<-slots
		}()
	}
	wg.Wait()
}

func readVersions(file string) []*version {
	data, err := os.ReadFile(file)
	check(err)
	var versions []*version
	for _, line := range strings.Split(string(data), "\n") {
		name, path, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		impl, number, _ := strings.Cut(name, "-")
		parts := strings.SplitN(number, ".", 3)
		_, err := os.Stat(filepath.Join(path, "bin/nix-instantiate"))
		check(err)
		versions = append(versions, &version{impl: impl, minor: parts[0] + "." + parts[1], path: path,
			states: map[string]string{}, docs: map[string]doc{}, featureDocs: map[string]string{}})
	}
	return versions
}

// run runs one of v's programs and returns stdout, stderr and whether it worked.
func (v *version) run(features, deprecated []string, program string, args ...string) (string, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	home := filepath.Join(os.TempDir(), "nixls-gen", v.impl+v.minor)
	check(os.MkdirAll(home, 0o755))
	config := "experimental-features = " + strings.Join(features, " ")
	if len(deprecated) > 0 {
		config += "\nextra-deprecated-features = " + strings.Join(deprecated, " ")
	}
	if program == "nix-instantiate" && v.minor != "2.3" {
		args = append([]string{"--store", "dummy://"}, args...)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(v.path, "bin", program), args...)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "NIX_CONF_DIR=" + home, "NIX_STATE_DIR=" + home, "NIX_CONFIG=" + config}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		check(fmt.Errorf("%s %s: %w", v.path, program, ctx.Err()))
	}
	return stdout.String(), stderr.String(), err == nil
}

func (v *version) dump() {
	command := []string{"nix-command"}
	if out, _, ok := v.run(command, nil, "nix", "__dump-xp-features"); ok {
		check(json.Unmarshal([]byte(out), &v.featureDocs))
	}
	if out, _, ok := v.run(command, nil, "nix", "__dump-language"); ok {
		// Older versions keep builtins and constants apart. Newer ones have one map,
		// in which "builtins" is an entry like any other.
		var maps map[string]json.RawMessage
		check(json.Unmarshal([]byte(out), &maps))
		if _, flat := maps["abort"]; flat {
			check(json.Unmarshal([]byte(out), &v.docs))
			return
		}
		check(json.Unmarshal(maps["builtins"], &v.docs))
		check(json.Unmarshal(maps["constants"], &v.docs))
	} else if out, _, ok := v.run(command, nil, "nix", "__dump-builtins"); ok {
		check(json.Unmarshal([]byte(out), &v.docs))
	}
}

func (v *version) findFeatures(candidates []string) {
	if v.minor == "2.3" {
		return
	}
	_, stderr, _ := v.run(candidates, nil, "nix-instantiate", "--parse", "-E", "1")
	for _, name := range candidates {
		if !strings.Contains(stderr, "unknown experimental feature '"+name+"'") {
			v.features = append(v.features, name)
		}
	}
}

func (v *version) names(features []string) []string {
	out, stderr, ok := v.run(features, nil, "nix-instantiate", "--eval", "--json", "--strict", "-E", "builtins.attrNames builtins")
	if !ok {
		check(fmt.Errorf("%s: %s", v.path, stderr))
	}
	var names []string
	check(json.Unmarshal([]byte(out), &names))
	return names
}

var undefined = regexp.MustCompile(`undefined variable '__([^']+)'`)

func (v *version) findBuiltins() {
	base := v.names(nil)
	for _, name := range base {
		v.states["b "+name] = ""
	}
	all := v.names(v.features)
	if len(all) > len(base) {
		for _, feature := range v.features {
			for _, name := range v.names([]string{feature}) {
				if !slices.Contains(base, name) {
					v.states["b "+name] = join(v.states["b "+name], feature)
				}
			}
		}
	}
	// A builtin is a global under its own name or under `__name`.
	v.plain = map[string]bool{}
	names := all
	for {
		src := "[ __" + strings.Join(names, " __") + " ]"
		_, stderr, ok := v.run(v.features, nil, "nix-instantiate", "--parse", "-E", src)
		if ok {
			break
		}
		match := undefined.FindStringSubmatch(stderr)
		if match == nil || v.plain[match[1]] {
			check(fmt.Errorf("%s: %s", v.path, stderr))
		}
		v.plain[match[1]] = true
		names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == match[1] })
	}
	src := "[ "
	for name := range v.plain {
		src += name + " "
	}
	if _, stderr, ok := v.run(v.features, nil, "nix-instantiate", "--parse", "-E", src+"]"); !ok {
		check(fmt.Errorf("%s: %s", v.path, stderr))
	}
}

func join(states, state string) string {
	if states == "" {
		return state
	}
	return states + "|" + state
}

var disabled = regexp.MustCompile(`experimental (?:Nix |Lix )?feature '([^']+)' is disabled`)

func (v *version) callGated(gated map[string]bool) {
	for name := range gated {
		if state, ok := v.states["b "+name]; !ok || state != "" {
			continue
		}
		// The type of the argument is checked before the feature.
		for _, argument := range []string{`{ type = "indirect"; id = "x"; }`, `"/x"`} {
			_, stderr, _ := v.run(nil, nil, "nix-instantiate", "--eval", "-E", "builtins."+name+" "+argument)
			if match := disabled.FindStringSubmatch(stderr); match != nil {
				v.states["b "+name] = match[1]
			}
		}
	}
}

// findSyntax records for each sample "" when it parses, "f" when feature f
// allows it, "!f" when feature f forbids it and "~f" when Lix's deprecated
// feature f allows it.
func (v *version) findSyntax() {
	var deprecated map[string]string
	if out, _, ok := v.run([]string{"nix-command"}, nil, "nix", "__dump-dp-features"); ok {
		check(json.Unmarshal([]byte(out), &deprecated))
	}
	for _, sample := range samples {
		file := filepath.Join(os.TempDir(), "nixls-gen", v.impl+v.minor+".nix")
		check(os.WriteFile(file, []byte(sample.src), 0o644))
		parses := func(features, deprecated []string) bool {
			_, _, ok := v.run(features, deprecated, "nix-instantiate", "--parse", file)
			return ok
		}
		key := "s " + sample.name
		if parses(nil, nil) {
			v.states[key] = ""
			if !parses(v.features, nil) {
				for _, feature := range v.features {
					if !parses([]string{feature}, nil) {
						v.states[key] = "!" + feature
					}
				}
			}
			continue
		}
		if parses(v.features, nil) {
			for _, feature := range v.features {
				if parses([]string{feature}, nil) {
					v.states[key] = join(v.states[key], feature)
				}
			}
			continue
		}
		for feature := range deprecated {
			if parses(nil, []string{feature}) {
				v.states[key] = "~" + feature
			}
		}
	}
}

// ranges writes the versions that have key as "impl first-last condition",
// joined by ";". The last version of an implementation leaves the range open.
func ranges(versions []*version, state func(*version) (string, bool)) string {
	var out []string
	for i := 0; i < len(versions); i++ {
		condition, ok := state(versions[i])
		if !ok {
			continue
		}
		j := i
		for j+1 < len(versions) && versions[j+1].impl == versions[i].impl {
			if next, ok := state(versions[j+1]); !ok || next != condition {
				break
			}
			j++
		}
		last := versions[j].minor
		if j+1 == len(versions) || versions[j+1].impl != versions[j].impl {
			last = ""
		}
		out = append(out, strings.TrimSpace(versions[i].impl+" "+versions[i].minor+"-"+last+" "+condition))
		i = j
	}
	return strings.Join(out, ";")
}

func write(versions []*version) {
	fmt.Println("# Generated by gen.go from the binaries in versions.txt. Do not edit.")
	fmt.Println("# The documentation is from the Nix and Lix manuals, LGPL-2.1.")
	for _, v := range versions {
		row("version", v.impl, v.minor)
	}
	keys := map[string]bool{}
	features := map[string]bool{}
	for _, v := range versions {
		for key := range v.states {
			keys[key] = true
		}
		for _, name := range v.features {
			features[name] = true
		}
	}
	for _, name := range sorted(features) {
		row("feature", name, ranges(versions, func(v *version) (string, bool) { return "", slices.Contains(v.features, name) }))
	}
	for _, key := range sorted(keys) {
		where := ranges(versions, func(v *version) (string, bool) { state, ok := v.states[key]; return state, ok })
		kind, name, _ := strings.Cut(key, " ")
		if kind == "s" {
			row("syntax", name, where)
			continue
		}
		form, best := "prefixed", doc{}
		plain := map[bool]bool{}
		for _, v := range versions {
			if _, ok := v.states[key]; ok {
				plain[v.plain[name]] = true
			}
		}
		if len(plain) > 1 {
			fmt.Fprintln(os.Stderr, name, "is a plain global in some versions only")
		}
		if plain[true] {
			form = "plain"
		}
		// The newest Nix comes last, and Lix only fills in what Nix lacks.
		for _, v := range versions {
			if d, ok := v.docs[name]; ok && (v.impl == "nix" || best.Doc == "") {
				best = d
			}
		}
		arity := len(best.Args)
		if best.Arity != nil {
			arity = *best.Arity
		}
		row("builtin", name, where, form, fmt.Sprint(arity), strings.Join(best.Args, " "), escape(best.Doc))
	}
}

func row(cells ...string) { fmt.Println(strings.Join(cells, "\t")) }

var link = regexp.MustCompile(`\]\(@docroot@/([^)#]*)\.(?:md|html)`)

func escape(s string) string {
	s = link.ReplaceAllString(strings.TrimSpace(s), "](https://nix.dev/manual/nix/latest/$1.html")
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\t", "\\t").Replace(s)
}

func sorted(set map[string]bool) []string {
	var keys []string
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
