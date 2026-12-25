package server

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/symbols"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// settings.go finds the other places that set an option in the same configuration. The
// word index names the files that may set it. From each of those and from the file with
// the question, it follows the imports up to the configurations that load them. Two files
// that no configuration has in common say nothing about each other.

const (
	// maxShownSettings is how many places a hover lists.
	maxShownSettings = 5
	// maxSettingFiles is how many files may set an option before the hover gives up.
	maxSettingFiles = 200
	// maxRoutes bounds the ways from a file up to the configurations with it.
	maxRoutes = 64
)

// keptModules has what the closed files say as modules. A file is read again when its
// stamp changes.
type keptModules struct {
	mu    sync.Mutex
	files map[string]closedModule
	from  passedFrom
	loads map[string]*closedLoads // by the file that is loaded
}

// closedLoads has the files that may load one, and the parents in those that were closed.
// It is good until something changes on disk.
type closedLoads struct {
	paths []string
	in    map[string]loadedBy
}

type closedModule struct {
	stamp symbols.Stamp
	*moduleFile
}

// moduleFile is which paths a file has, and what it says as modules. Modules is nil until
// something needs it, as most files with the name of another do not import it.
type moduleFile struct {
	mentions pathMentions
	*scopes.Modules
}

// settingPlace is one place that sets an option.
type settingPlace struct {
	path string
	scopes.Setting
}

// otherSetting is what is known about a place next to the one with the question.
type otherSetting struct {
	settingPlace
	conditional bool
	wins, loses bool
}

// moduleKey is a module of a file.
type moduleKey struct {
	path   string
	module int
}

// choice is a scopes.Choice of a file.
type choice struct {
	path string
	scopes.Choice
}

// byName is the start of the side of a choice between files that a value names, as in
// `./hosts + "/${name}"`. The rest is the value.
const byName = "name "

// route is a way from a configuration down to a module.
type route struct {
	top  moduleKey
	when []choice
}

// parentModule loads another module.
type parentModule struct {
	moduleKey
	when []choice
}

type settingSearch struct {
	*passedSearch
	modules map[string]*moduleFile
	parents map[string]loadedBy
}

// loadedBy has the modules that load a file. alone says that the file may also be used in
// a way that the code does not show.
type loadedBy struct {
	parents []parentModule
	alone   bool
}

// otherSettings returns the setting at pos and the other places in the same configuration
// that set the option.
func (h *Handler) otherSettings(ctx context.Context, doc *document, pos syntax.Position) (this scopes.Setting, others []otherSetting, ok bool) {
	modules, err := doc.file.Modules(ctx)
	if err != nil {
		return this, nil, false
	}
	at := slices.IndexFunc(modules.Settings, func(s scopes.Setting) bool {
		return !positionLess(pos, s.Name.Start) && !positionLess(s.Name.End, pos)
	})
	if at < 0 {
		return this, nil, false
	}
	this = modules.Settings[at]
	s := &settingSearch{
		passedSearch: &passedSearch{h: h, ctx: ctx, doc: doc, files: map[string]*callerFile{}},
		modules:      map[string]*moduleFile{}, parents: map[string]loadedBy{},
	}
	words := make([]symbols.Word, len(this.Loc))
	for i, name := range this.Loc {
		words[i] = symbols.NameWord(name)
	}
	paths, few := s.filesWith(func(has symbols.Words) bool {
		return !slices.ContainsFunc(words, func(w symbols.Word) bool { return !has.Has(w) })
	})
	if !few || len(paths) > maxSettingFiles+len(doc.snap.Open) {
		return this, nil, true
	}
	if !slices.Contains(paths, doc.path) {
		paths = append(paths, doc.path)
	}
	s.readAll(paths, true)
	var same []settingPlace
	for _, path := range paths {
		if ctx.Err() != nil {
			return this, nil, false
		}
		file := s.moduleFile(path, true)
		if file == nil {
			continue
		}
		for _, other := range file.Settings {
			if slices.Equal(other.Loc, this.Loc) && (path != doc.path || other.Name != this.Name) {
				same = append(same, settingPlace{path, other})
			}
		}
	}
	if len(same) == 0 {
		return this, nil, true
	}
	from, whole := s.routes(moduleKey{doc.path, this.Module}, nil)
	from = also(from, doc.path, this.When)
	for _, other := range same {
		to, all := s.routes(moduleKey{other.path, other.Module}, nil)
		found := otherSetting{settingPlace: other}
		if found.connect(from, also(to, other.path, other.When), whole && all, this) {
			others = append(others, found)
		}
	}
	return this, others, ctx.Err() == nil
}

// also returns routes with more conditions.
func also(routes []route, path string, when []scopes.Choice) []route {
	longer := make([]route, len(routes))
	for i, r := range routes {
		longer[i] = route{r.top, slices.Concat(r.when, choicesOf(path, when))}
	}
	return longer
}

func choicesOf(path string, when []scopes.Choice) []choice {
	choices := make([]choice, len(when))
	for i, c := range when {
		choices[i] = choice{path, c}
	}
	return choices
}

// connect compares the routes to this setting and to o. It reports whether both can be in
// one configuration.
func (o *otherSetting) connect(from, to []route, whole bool, this scopes.Setting) bool {
	related, always := false, whole
	o.conditional = true
	loses := true // this line counts wherever o does
	for _, a := range from {
		certain := false
		for _, b := range to {
			if a.top != b.top || slices.ContainsFunc(b.when, func(c choice) bool { return excluded(c, a.when) }) || importedApart(a.when, b.when) {
				continue
			}
			related = true
			// A condition that this line has too says nothing new.
			if within(withoutNames(b.when), a.when) {
				o.conditional = false
			}
			certain = certain || within(b.when, a.when)
			loses = loses && within(withoutNames(a.when), b.when)
		}
		always = always && certain
	}
	if !related || !always {
		return related
	}
	switch stronger(o.Setting, this) {
	case 1:
		o.wins = true
	case -1:
		o.loses = loses
	}
	return true
}

func withoutNames(when []choice) []choice {
	return slices.DeleteFunc(slices.Clone(when), func(c choice) bool { return strings.HasPrefix(c.Side, byName) })
}

// excluded reports whether c cannot be together with one of when.
func excluded(c choice, when []choice) bool {
	return slices.ContainsFunc(when, func(other choice) bool {
		if c.path != other.path || c.Side == other.Side {
			return false
		}
		// Two names in a file may be the same variable, which has one value at a time.
		return c.At == other.At || strings.HasPrefix(c.Side, byName) && strings.HasPrefix(other.Side, byName)
	})
}

// importedApart reports whether a file imports the two for different reasons, such as one
// on Linux and the other on macOS. Nothing tells whether both can be true.
func importedApart(a, b []choice) bool {
	return slices.ContainsFunc(a, func(c choice) bool {
		return c.Side == scopes.Imported && !slices.Contains(b, c) && slices.ContainsFunc(b, func(other choice) bool {
			return other.Side == scopes.Imported && other.path == c.path && !slices.Contains(a, other)
		})
	})
}

func within(when, in []choice) bool {
	return !slices.ContainsFunc(when, func(c choice) bool { return !slices.Contains(in, c) })
}

// stronger returns 1 if a wins over b, -1 if it loses, and 0 if they merge or the code
// does not say. `a.b = mkForce { c = 1; };` gives its priority to a.b or to a.b.c,
// depending on which one is the option. So the answer must be the same for both.
func stronger(a, b scopes.Setting) int {
	if a.Priority == 0 || b.Priority == 0 {
		return 0
	}
	at := func(s scopes.Setting, depth int) int {
		if s.Depth <= depth {
			return s.Priority
		}
		return scopes.PlainPriority
	}
	last := 0
	for depth := len(a.Loc); depth > 0; depth-- {
		now := 0
		switch x, y := at(a, depth), at(b, depth); {
		case x < y:
			now = 1
		case x > y:
			now = -1
		}
		if depth == len(a.Loc) {
			last = now
		} else if now != 0 && now != last {
			return 0
		}
	}
	return last
}

// routes returns the ways down to a module from the modules that nothing loads. It is not
// complete if there are too many. way has the modules below, which import each other in a
// circle if one comes back.
func (s *settingSearch) routes(to moduleKey, way []moduleKey) (routes []route, complete bool) {
	if to.module != scopes.WholeFile {
		return []route{{top: to}}, true
	}
	if len(way) >= maxImportHops {
		return []route{{top: to}}, false
	}
	by := s.loadedBy(to.path)
	complete = true
	for _, p := range by.parents {
		if p.moduleKey == to || slices.Contains(way, p.moduleKey) {
			continue
		}
		above, all := s.routes(p.moduleKey, append(slices.Clip(way), to))
		complete = complete && all
		for _, r := range above {
			if len(routes) >= maxRoutes {
				return routes, false
			}
			routes = append(routes, route{r.top, slices.Concat(r.when, p.when)})
		}
	}
	if by.alone || len(routes) == 0 {
		routes = append(routes, route{top: to})
	}
	return routes, complete
}

func (s *settingSearch) loadedBy(target string) loadedBy {
	if by, known := s.parents[target]; known {
		return by
	}
	var by loadedBy
	if !s.doc.state.IsFlake(target) {
		by = s.findLoads(target)
	}
	s.parents[target] = by
	return by
}

func (s *settingSearch) findLoads(target string) (by loadedBy) {
	loads := s.savedLoads(target)
	open := s.openPaths()
	if len(loads.paths)+len(open) > maxMentions {
		return loadedBy{alone: true}
	}
	kept := &s.h.modules
	kept.mu.Lock()
	unread := slices.DeleteFunc(slices.Clone(loads.paths), func(path string) bool {
		_, known := loads.in[path]
		return known
	})
	kept.mu.Unlock()
	s.readAll(unread, false)
	for _, path := range loads.paths {
		if s.doc.snap.Open[path] != nil {
			continue
		}
		kept.mu.Lock()
		in, known := loads.in[path]
		kept.mu.Unlock()
		if !known {
			in = s.loadsIn(path, target)
			if s.ctx.Err() != nil {
				return loadedBy{alone: true}
			}
			kept.mu.Lock()
			loads.in[path] = in
			kept.mu.Unlock()
		}
		by.add(in)
	}
	for _, path := range open {
		by.add(s.loadsIn(path, target))
	}
	return by
}

func (by *loadedBy) add(in loadedBy) {
	by.parents = append(by.parents, in.parents...)
	by.alone = by.alone || in.alone
}

// savedLoads returns what is kept about the closed files that may load target.
func (s *settingSearch) savedLoads(target string) *closedLoads {
	kept := &s.h.modules
	from := passedFrom{s.h.passed.indexed.Load(), s.doc.snap.Disk, s.h.own.places.Load()}
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if kept.loads == nil || kept.from != from {
		kept.from, kept.loads = from, map[string]*closedLoads{}
	}
	loads := kept.loads[target]
	if loads == nil {
		need := mentionNeedOf(target, s.doc.state.Root)
		loads = &closedLoads{s.savedWith(need.mayBeIn), map[string]loadedBy{}}
		kept.loads[target] = loads
	}
	return loads
}

// loadsIn returns the modules of a file that load target.
func (s *settingSearch) loadsIn(path, target string) (by loadedBy) {
	file := s.moduleFile(path, false)
	if file == nil {
		return by
	}
	count, listed, built := file.mentions.of(target)
	by.alone = path != target && listed != notListed
	if count == 0 && len(built) == 0 {
		return by
	}
	if file = s.moduleFile(path, true); file == nil {
		return loadedBy{alone: true}
	}
	literals := map[int]bool{}
	for _, l := range file.Loads {
		when := choicesOf(path, l.When)
		if l.Literal != "" {
			if !leads(path, l.Literal, target) {
				continue
			}
			literals[l.Start] = true
		} else {
			i := slices.IndexFunc(built, func(at int) bool { return l.Start <= at && at < l.End })
			if i < 0 {
				continue
			}
			when = append(when, choice{path, scopes.Choice{At: l.Start, Side: byName + file.mentions.valueAt(built[i], target)}})
			built = slices.Delete(built, i, i+1)
		}
		by.parents = append(by.parents, parentModule{moduleKey{path, l.Module}, when})
	}
	by.alone = by.alone || count > len(literals) || path != target && len(built) > 0
	return by
}

// moduleFile returns which paths a file has, and with modules also what it says as
// modules. It is nil if the file cannot be read.
func (s *settingSearch) moduleFile(path string, modules bool) *moduleFile {
	if file, known := s.modules[path]; known && (file == nil || file.Modules != nil || !modules) {
		return file
	}
	file := s.readModules(path, modules)
	s.modules[path] = file
	return file
}

// readAll reads files at the same time, for moduleFile to have them.
func (s *settingSearch) readAll(paths []string, modules bool) {
	files := make([]*moduleFile, len(paths))
	_ = parallel(s.ctx, len(paths), func(i int) error {
		if known, ok := s.modules[paths[i]]; ok && (known == nil || known.Modules != nil || !modules) {
			files[i] = known
		} else {
			files[i] = s.readModules(paths[i], modules)
		}
		return nil
	})
	for i, path := range paths {
		s.modules[path] = files[i]
	}
}

func (s *settingSearch) readModules(path string, modules bool) *moduleFile {
	if open := s.doc.snap.Open[path]; open != nil {
		return moduleFileOf(s.ctx, path, open.File, modules)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() >= largeFile {
		return nil // so long a file is generated
	}
	kept := &s.h.modules
	stamp := symbols.StampOf(info)
	kept.mu.Lock()
	known, ok := kept.files[path]
	kept.mu.Unlock()
	if ok && known.stamp == stamp && (known.Modules != nil || !modules) {
		return known.moduleFile
	}
	stamp = symbols.SettledStamp(info)
	content, err := vfs.ReadRegular(path)
	if err != nil {
		return nil
	}
	leave, err := closedFiles.enter(s.ctx, len(content))
	if err != nil {
		return nil
	}
	defer leave()
	file := moduleFileOf(s.ctx, path, facts.NewFile(content).In(s.doc.snap.Dialect), modules)
	if file != nil && stamp != 0 {
		kept.put(path, closedModule{stamp, file}, s.doc.state.Files)
	}
	return file
}

// put keeps a file, and drops those that are gone from time to time.
func (k *keptModules) put(path string, file closedModule, files []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.files == nil {
		k.files = map[string]closedModule{}
	}
	if len(k.files) > len(files) {
		maps.DeleteFunc(k.files, func(path string, _ closedModule) bool {
			_, found := slices.BinarySearch(files, path)
			return !found
		})
	}
	k.files[path] = file
}

func moduleFileOf(ctx context.Context, path string, file *facts.File, modules bool) *moduleFile {
	of := &moduleFile{mentions: mentionsOf(path, file.Content())}
	if modules {
		var err error
		if of.Modules, err = file.Modules(ctx); err != nil {
			return nil
		}
	}
	return of
}

// settingsHover adds the other places that set the option at pos to hover, which is nil if
// nothing else is known.
func (h *Handler) settingsHover(ctx context.Context, doc *document, pos syntax.Position, hover *Hover) *Hover {
	this, others, ok := h.otherSettings(ctx, doc, pos)
	if !ok {
		return hover
	}
	if this.Group && !h.isOption(ctx, doc, pos, this.Loc) {
		others = nil // it may be a part of a path, and the others have other parts
	}
	text := settingsMarkdown(doc, this, others)
	switch {
	case text == "":
		return hover
	case hover == nil:
		return &Hover{Contents: MarkupContent{Kind: "markdown", Value: text}, Range: toProtocolRange(this.Name)}
	case strings.Contains(hover.Contents.Value, evaluatedValue):
		return hover // it has the places already
	}
	hover.Contents.Value += "\n\n---\n" + text
	return hover
}

func (h *Handler) isOption(ctx context.Context, doc *document, pos syntax.Position, loc []string) bool {
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return false
	}
	views, _ := h.optionViewsIn(doc.path, file.OptionModuleAt(doc.tree, pos))
	return optionType(views, loc) != ""
}

func settingsMarkdown(doc *document, this scopes.Setting, others []otherSetting) string {
	// The strong ones first, as they matter most.
	rank := func(o otherSetting) int {
		if o.Priority == 0 {
			return scopes.PlainPriority
		}
		return min(o.Priority, scopes.PlainPriority)
	}
	slices.SortStableFunc(others, func(a, b otherSetting) int { return rank(a) - rank(b) })
	var b strings.Builder
	for i, o := range others {
		if i == 0 {
			b.WriteString("Also set in:\n")
		}
		if i == maxShownSettings {
			fmt.Fprintf(&b, "- and %d more\n", len(others)-i)
			break
		}
		b.WriteString("- " + o.markdown(doc) + "\n")
	}
	if this.Priority != 0 && this.Priority != scopes.PlainPriority {
		if len(others) > 0 {
			b.WriteString("\n")
		}
		b.WriteString("This line has " + priorityText(this.Priority) + ". The lowest number wins, and a plain value has 100.")
	}
	return strings.TrimSpace(b.String())
}

func (o *otherSetting) markdown(doc *document) string {
	name := o.path
	if rel, ok := doc.state.Rel(o.path); ok {
		name = rel
	}
	var says []string
	if o.Value != "" {
		says = append(says, codeSpan(o.Value))
	}
	if o.Priority != 0 {
		says = append(says, priorityText(o.Priority))
	}
	switch {
	case o.conditional:
		says = append(says, "conditional")
	case o.wins:
		says = append(says, "wins over this line")
	case o.loses:
		says = append(says, "loses to this line")
	}
	link := fileLink(name, address(doc.snap, o.path).URI, int(o.Range.Start.Line))
	if len(says) == 0 {
		return link
	}
	return link + ": " + strings.Join(says, ", ")
}

func priorityText(number int) string {
	if number == scopes.PlainPriority {
		return "plain (100)"
	}
	name := eval.PriorityName(number)
	if strings.HasPrefix(name, "mkOverride") {
		return codeSpan(name)
	}
	return fmt.Sprintf("%s (%d)", codeSpan(name), number)
}

// usesBeside returns the places that otherSettings does.
func (h *Handler) usesBeside(ctx context.Context, doc *document, pos syntax.Position) (uses []use) {
	this, others, _ := h.otherSettings(ctx, doc, pos)
	if this.Group && !h.isOption(ctx, doc, pos, this.Loc) {
		return nil
	}
	for _, o := range others {
		uses = append(uses, use{path: o.path, r: o.Range})
	}
	return uses
}
