package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/eval"
)

// evalPackages remembers the package lists of one configuration for the next
// preview. Previous is the last list that differs from Current.
type evalPackages struct {
	Current  []eval.Package `json:"current"`
	Previous []eval.Package `json:"previous"`
}

// maxShownPackages bounds each part of a preview.
const maxShownPackages = 300

// preview says how the packages of host would change. It only evaluates: nothing
// is built, and the running system is neither read nor changed. With changes that
// are not committed it compares with the last commit, else with the evaluation
// before.
func (ev *evaluation) preview(ctx context.Context, engine *eval.Engine, host eval.Host) (string, error) {
	engine.Refresh(ctx)
	now, err := engine.Packages(ctx, host, "")
	if err != nil {
		return "", err
	}
	now = slices.Clone(now)
	slices.SortFunc(now, func(a, b eval.Package) int {
		return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version)
	})
	now = slices.Compact(now)

	path := evalMemoryPath(ev.cache, ev.root, "packages-"+host.Kind+"-"+hashName(host.Name))
	var saved evalPackages
	known := readJSON(path, &saved)
	if known && !slices.Equal(saved.Current, now) {
		saved.Previous = saved.Current
	}
	saved.Current = now
	writeJSON(path, saved)

	text := "# Packages of " + codeSpan(host.Name) + "\n\n"
	note := ""
	if rev, dirty := engine.Head(ctx); rev != "" && dirty {
		before, err := engine.Packages(ctx, host, rev)
		if err == nil {
			return text + comparePackages(before, now, "the last commit, "+codeSpan(rev[:min(len(rev), 10)])), nil
		}
		var failure *eval.Error
		if !errors.As(err, &failure) {
			return "", err
		}
		note = "The last commit does not evaluate: " + plainLine(failure.Message) + "\n\n"
	}
	if saved.Previous == nil {
		return text + note + fmt.Sprintf("It has %d packages. There is nothing to compare them with yet. The next preview shows what changed since this one.\n", len(now)), nil
	}
	return text + note + comparePackages(saved.Previous, now, "the previous evaluation"), nil
}

func comparePackages(before, now []eval.Package, what string) string {
	versions := func(packages []eval.Package) map[string][]string {
		found := map[string][]string{}
		for _, p := range packages {
			if !slices.Contains(found[p.Name], p.Version) {
				found[p.Name] = append(found[p.Name], p.Version)
			}
		}
		for _, list := range found {
			slices.Sort(list)
		}
		return found
	}
	show := func(list []string) string {
		return strings.ReplaceAll(strings.Trim(strings.Join(list, ", "), ", "), ", ,", ",")
	}
	old, new := versions(before), versions(now)
	var added, removed, changed []string
	for _, name := range slices.Sorted(maps.Keys(new)) {
		was, ok := old[name]
		switch {
		case !ok:
			added = append(added, strings.TrimSpace(name+" "+show(new[name])))
		case !slices.Equal(was, new[name]):
			from, to := show(was), show(new[name])
			if from == "" {
				from = "no version"
			}
			if to == "" {
				to = "no version"
			}
			changed = append(changed, name+" "+from+" → "+to)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if _, ok := new[name]; !ok {
			removed = append(removed, strings.TrimSpace(name+" "+show(old[name])))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Compared with %s: %d added, %d removed, %d changed.\n", what, len(added), len(removed), len(changed))
	for _, part := range []struct {
		title string
		lines []string
	}{{"Changed version", changed}, {"Added", added}, {"Removed", removed}} {
		if len(part.lines) == 0 {
			continue
		}
		b.WriteString("\n## " + part.title + "\n\n")
		for i, line := range part.lines {
			if i == maxShownPackages {
				fmt.Fprintf(&b, "- and %d more\n", len(part.lines)-i)
				break
			}
			b.WriteString("- " + codeSpan(line) + "\n")
		}
	}
	b.WriteString("\nThis lists the packages on the PATH of the system and its users. nixls evaluated them and built nothing.\n")
	return b.String()
}
