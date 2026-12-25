package server

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"maps"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/optiondecl"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/units"
	"github.com/wesleybaldwin/nix-lsp/internal/lsp"
)

// ownoptions.go keeps an index of the options that the workspace declares. Nothing
// happens before the first question about an option. Then one goroutine at a time
// reads the files in the background, and later the files that changed. Questions
// never wait for it.

const (
	ownWorkers = 4
	// ownRounds bounds how many helper functions may stand between an option and
	// mkOption when they are in different files.
	ownRounds = 4
	// ownKept is how many parsed files a pass keeps for others that import them.
	ownKept = 32
	// ownChanges is how many options may change before the index is built again.
	ownChanges = 500
)

// optionMakers are the names that every declaration of an option goes through. A
// submodule can have its options in another file.
var optionMakers = []string{"mkOption", "mkEnableOption", "mkPackageOption", "submodule", "submoduleWith"}

type ownOptions struct {
	index atomic.Pointer[options.Index] // nil while there is nothing to tell
	// places has the submodules of each file.
	places atomic.Pointer[map[string][]optiondecl.Place]

	mu      sync.Mutex
	asked   bool
	running bool
	full    bool            // every file needs a look
	stale   map[string]bool // files that changed, and whether that is on disk
	due     time.Time       // when the last edit has been quiet for long enough
	idle    chan struct{}   // closed when the goroutine ends
	eager   bool            // tests set it to have no delay after an edit
	asking  map[string]bool // names to look for, see lookForNames
	// unitsAsked says that something asked for the systemd units, and unitsDue that they
	// were not read since. See units.go.
	unitsAsked, unitsDue bool

	// Only the goroutine touches these.
	files  map[string]*declaringFile
	makers map[string]bool            // optionMakers and the helper functions known to lead to them
	built  *options.Index             // the last index of everything
	since  map[string]bool            // the options that changed since, by options.Key
	names  map[string]map[string]bool // the files that use each name somebody asked about
	paths  *pathAnswers               // see answers
	units  *units.Index               // nil until somebody asks
	defs   map[string]*units.File     // what units is built from
}

// declaringFile is what stays of a file that declares options or helps to.
type declaringFile struct {
	hash    uint64
	saved   bool     // the files that use this one know its current content
	helpers []string // see optiondecl.Helpers
	word    string   // how the path in an import of this file ends, if it is a helper itself
	result  optiondecl.Result
}

// words are what other files have in their source if they use a helper of this one.
func (f *declaringFile) words() []string {
	if f.word == "" {
		return f.helpers
	}
	return append(slices.Clone(f.helpers), f.word)
}

var ownSeed = maphash.MakeSeed()

// ownOptionsNow returns the index as it is. The first call starts the work.
func (h *Handler) ownOptionsNow() *options.Index {
	own := &h.own
	own.mu.Lock()
	defer own.mu.Unlock()
	if !own.asked {
		own.asked, own.full = true, true
		h.startOwnOptions()
	}
	return own.index.Load()
}

// ownFilesChanged says that files changed, on disk or only in the editor.
func (h *Handler) ownFilesChanged(onDisk bool, paths ...string) {
	own := &h.own
	own.mu.Lock()
	defer own.mu.Unlock()
	if !own.asked {
		return
	}
	if own.stale == nil {
		own.stale = map[string]bool{}
	}
	for _, path := range paths {
		own.stale[path] = own.stale[path] || onDisk
	}
	if !onDisk && !own.eager {
		own.due = time.Now().Add(editDebounce)
	}
	h.startOwnOptions()
}

// ownFileSaved handles didSave, for clients that do not watch files.
func (h *Handler) ownFileSaved(params json.RawMessage) {
	if decoded, err := decode[textDocumentParams](lsp.MethodTextDocumentDidSave, params); err == nil {
		if path, err := uriPath(decoded.TextDocument.URI); err == nil {
			h.ownFilesChanged(true, path)
		}
	}
}

// startOwnOptions needs own.mu held.
func (h *Handler) startOwnOptions() {
	if !h.own.running {
		h.own.running, h.own.idle = true, make(chan struct{})
		h.session.Go(h.keepOwnOptions)
	}
}

// waitOwnOptions returns once the index has every change. For tests.
func (h *Handler) waitOwnOptions(ctx context.Context) error {
	h.ownOptionsNow()
	h.own.mu.Lock()
	idle := h.own.idle
	h.own.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Handler) keepOwnOptions(ctx context.Context) {
	own := &h.own
	finished := false
	defer func() {
		if !finished { // a panic
			own.mu.Lock()
			own.stop()
			own.mu.Unlock()
		}
	}()
	for {
		stale, asking, full, readUnits, ok := own.next(ctx, h.session)
		if !ok {
			finished = true
			return
		}
		pass := &ownPass{ctx: ctx, snap: h.session.Snapshot(), files: own.files, makers: own.makers, paths: own.paths}
		if full {
			pass.readAll()
		} else {
			pass.readChanged(stale)
		}
		if own.names == nil {
			own.names, own.paths = map[string]map[string]bool{}, &pathAnswers{}
			pass.paths = own.paths
		}
		named := pass.lookForNames(own.names, asking, stale, full)
		var found map[string]*units.File
		if readUnits {
			found = pass.readUnits(own.defs, stale, full || own.defs == nil, &h.symbols.names)
		}
		if ctx.Err() != nil {
			continue // next ends the loop
		}
		if found != nil {
			own.defs, own.units = found, units.NewIndex(found)
		}
		before := own.index.Load()
		own.files, own.makers = pass.files, pass.makers
		if full || pass.moved {
			own.publishPlaces()
		}
		own.update(pass.changed, full || pass.regrouped)
		if full || named || found != nil || pass.moved || pass.regrouped || pass.reread || own.index.Load() != before {
			view := own.view()
			view.units = own.units
			h.session.Update(func(next *Snapshot) []string {
				next.Own = view
				return nil
			})
		}
		if full {
			// The pass leaves garbage that an idle server would keep.
			debug.FreeOSMemory()
		}
	}
}

// update brings the index up to date after these options changed, or after all did.
func (own *ownOptions) update(changed map[string]bool, all bool) {
	if !all && len(changed) == 0 {
		return
	}
	if all || len(own.since)+len(changed) > ownChanges {
		own.since = nil
		own.built = options.New(joinOptions(own.files, nil))
		own.publish(own.built)
		return
	}
	// The index keeps the map, so it needs a new one.
	since := maps.Clone(own.since)
	if since == nil {
		since = map[string]bool{}
	}
	maps.Copy(since, changed)
	own.since = since
	own.publish(own.built.With(joinOptions(own.files, since), since))
}

func (own *ownOptions) publish(index *options.Index) {
	if index.Len() == 0 {
		index = nil
	}
	own.index.Store(index)
}

func (own *ownOptions) publishPlaces() {
	places := map[string][]optiondecl.Place{}
	for _, path := range slices.Sorted(maps.Keys(own.files)) {
		for _, place := range own.files[path].result.Places {
			places[place.File] = append(places[place.File], place)
		}
	}
	own.places.Store(&places)
}

// hasPlaces reports whether the file has a submodule.
func (own *ownOptions) hasPlaces(path string) bool {
	places := own.places.Load()
	return places != nil && len((*places)[path]) > 0
}

// under returns the path of the option that has the module m of a file as a submodule,
// or nil. If several have it, the first is as good as any.
func (own *ownOptions) under(path string, m scopes.OptionModule) []string {
	places := own.places.Load()
	if places == nil {
		return nil
	}
	for _, start := range m.Functions {
		for _, place := range (*places)[path] {
			if !place.Whole && place.Start == start {
				return place.Under
			}
		}
	}
	if m.Whole {
		for _, place := range (*places)[path] {
			if place.Whole {
				return place.Under
			}
		}
	}
	return nil
}

// next takes the work there is. Without any it lets the goroutine end.
func (own *ownOptions) next(ctx context.Context, session *Session) (stale, asking map[string]bool, full, readUnits, ok bool) {
	for {
		own.mu.Lock()
		wait := time.Until(own.due)
		if ctx.Err() != nil || !own.full && len(own.stale) == 0 && len(own.asking) == 0 && !own.unitsDue || session.Snapshot().Disk == nil {
			own.stop()
			own.mu.Unlock()
			return nil, nil, false, false, false
		}
		if own.full || own.unitsDue || wait <= 0 {
			stale, asking, full, readUnits = own.stale, own.asking, own.full, own.unitsAsked
			own.stale, own.asking, own.full, own.unitsDue = nil, nil, false, false
			own.mu.Unlock()
			return stale, asking, full, readUnits, true
		}
		own.mu.Unlock()
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
}

func (own *ownOptions) stop() {
	own.running = false
	close(own.idle)
}

// ownPass brings files up to date with one snapshot.
type ownPass struct {
	ctx    context.Context
	snap   *Snapshot
	files  map[string]*declaringFile
	makers map[string]bool
	paths  *pathAnswers

	// helpers has the files that define each helper.
	helpers map[string][]string

	mu        sync.Mutex
	kept      map[string]*optiondecl.Source
	changed   map[string]bool // the options that are new, different or gone, by options.Key
	regrouped bool            // other files than before are parts of a submodule
	moved     bool            // submodules are at other places
	reread    bool            // other options than before are unreadable
}

// readAll looks at every file. It reads those that mention no helper once or twice,
// and parses only the others.
func (p *ownPass) readAll() {
	p.files, p.makers = map[string]*declaringFile{}, map[string]bool{}
	words := map[string]bool{}
	for _, name := range optionMakers {
		words[name] = true
	}
	p.extract(slices.Collect(maps.Keys(p.grow(words))))
}

// grow adds the files that mention one of the words, then those that use a helper of
// these files, and so on. It returns what it added or read again.
func (p *ownPass) grow(words map[string]bool) map[string]*declaringFile {
	paths := p.workspaceFiles()
	added := map[string]*declaringFile{}
	for range ownRounds {
		if len(words) == 0 {
			break
		}
		maps.Copy(p.makers, words)
		found := p.scan(paths, words)
		words = map[string]bool{}
		for path, file := range found {
			if old := p.files[path]; old != nil {
				file.result = old.result
			}
			p.files[path], added[path] = file, file
			for _, name := range file.words() {
				if !p.makers[name] {
					words[name] = true
				}
			}
		}
	}
	return added
}

// workspaceFiles lists the files to read. The options of nixpkgs are in the
// downloaded list, so a nixpkgs in the workspace only counts where the user has a
// file of it open.
func (p *ownPass) workspaceFiles() []string {
	var nixpkgs []string
	list := filepath.Join("nixos", "modules", "module-list.nix")
	for _, path := range p.snap.Disk.Files {
		if dir, ok := strings.CutSuffix(path, string(filepath.Separator)+list); ok {
			nixpkgs = append(nixpkgs, dir+string(filepath.Separator))
		}
	}
	var paths []string
	for _, path := range p.snap.Disk.Files {
		if p.snap.Open[path] == nil && !slices.ContainsFunc(nixpkgs, func(dir string) bool { return strings.HasPrefix(path, dir) }) {
			paths = append(paths, path)
		}
	}
	for path := range p.snap.Open {
		if p.has(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// has reports whether path is a file of the workspace.
func (p *ownPass) has(path string) bool {
	if inWorkspace(p.snap.Disk, path) {
		return true
	}
	if p.snap.Open[path] == nil || filepath.Ext(path) != ".nix" {
		return false
	}
	_, inside := p.snap.Disk.Rel(path)
	return inside || p.snap.Disk.Root == ""
}

// scan returns the files that mention one of the words, with the helpers they have.
func (p *ownPass) scan(paths []string, words map[string]bool) map[string]*declaringFile {
	found := map[string]*declaringFile{}
	var mu sync.Mutex
	p.each(paths, func(path string) {
		if file, _ := p.look(path, words); file != nil {
			mu.Lock()
			found[path] = file
			mu.Unlock()
		}
	})
	return found
}

// each calls f for all paths, for a few of them at a time.
func (p *ownPass) each(paths []string, f func(path string)) {
	var next atomic.Int64
	var workers sync.WaitGroup
	var failed atomic.Value
	for range min(ownWorkers, len(paths)) {
		workers.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(paths)) && p.ctx.Err() == nil; i = next.Add(1) - 1 {
				if err := guard(func() { f(paths[i]) }); err != nil {
					failed.Store(err)
				}
			}
		})
	}
	workers.Wait()
	if err := failed.Load(); err != nil {
		panic(err) // the session reports it
	}
}

// look reads a file. It returns nil for one that mentions none of the words.
func (p *ownPass) look(path string, words map[string]bool) (file *declaringFile, hash uint64) {
	source, leave := p.read(path)
	if source == nil {
		return nil, 0
	}
	defer leave()
	hash = maphash.Bytes(ownSeed, source.Content())
	if !mentionsAny(source.Content(), words) {
		return nil, hash
	}
	tree, err := source.Tree(p.ctx)
	if err != nil {
		return nil, hash
	}
	helpers, word := optiondecl.Helpers(&optiondecl.Source{Path: path, Tree: tree}, p.makers)
	return &declaringFile{hash: hash, saved: true, helpers: helpers, word: word}, hash
}

// read returns the content of a file, or nil. A large file is data, not a module.
func (p *ownPass) read(path string) (file *facts.File, leave func()) {
	file, leave = p.readAny(path)
	if file != nil && len(file.Content()) >= largeFile {
		leave()
		return nil, nil
	}
	return file, leave
}

// readAny is read for a file of any size.
func (p *ownPass) readAny(path string) (file *facts.File, leave func()) {
	if doc := p.snap.Open[path]; doc != nil {
		return doc.File, func() {}
	}
	content, leave, err := closedFiles.read(p.ctx, path)
	if err != nil {
		return nil, nil
	}
	return facts.NewFile(content).In(p.snap.Dialect), leave
}

// mentionsAny reports whether one of the words is in Nix source. A word that starts with
// a slash is a name in a path, and counts if the source also imports something.
func mentionsAny(source []byte, words map[string]bool) bool {
	imports, inPath := false, false
	for i := 0; i < len(source); i++ {
		if !wordByte(source[i]) {
			continue
		}
		start := i
		for i < len(source) && wordByte(source[i]) {
			i++
		}
		// callPackage and the like import too.
		imports = imports || string(source[start:i]) == "import" || strings.HasPrefix(string(source[start:i]), "call")
		inPath = inPath || start > 0 && source[start-1] == '/' && words[string(source[start-1:i])]
		if words[string(source[start:i])] || imports && inPath {
			return true
		}
	}
	return false
}

func wordByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == '\''
}

// extract finds the options of these files.
func (p *ownPass) extract(paths []string) {
	p.helpers = map[string][]string{}
	for _, path := range slices.Sorted(maps.Keys(p.files)) {
		for _, name := range slices.Compact(slices.Clone(p.files[path].helpers)) {
			p.helpers[name] = append(p.helpers[name], path)
		}
	}
	p.kept = map[string]*optiondecl.Source{}
	p.each(paths, func(path string) {
		file := p.files[path]
		var result optiondecl.Result
		if src := p.source(path); src != nil {
			if len(file.result.Options) > 0 && src.Tree.Root().HasError() {
				return // half typed, so what it had is better than what is readable now
			}
			result = optiondecl.Extract(src, optiondecl.Workspace{Load: p.load, Has: p.hasImport, Helper: func(name string) []*optiondecl.Source {
				return p.helperFiles(name, path)
			}})
		}
		if rel, ok := p.snap.Disk.Rel(path); ok {
			for i := range result.Options {
				result.Options[i].Declarations = []string{rel}
			}
		}
		p.compare(file.result, result)
		file.result = result
	})
}

// helperFiles returns the files that define a helper which the file at user has. Those
// of the same flake come before others.
func (p *ownPass) helperFiles(name, user string) []*optiondecl.Source {
	paths := p.helpers[name]
	if len(paths) > 1 {
		flake := p.snap.Disk.FlakeOf(user).Dir
		if near := slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return p.snap.Disk.FlakeOf(path).Dir != flake }); len(near) > 0 {
			paths = near
		}
	}
	if len(paths) > optiondecl.MaxHelpers {
		return nil
	}
	var found []*optiondecl.Source
	for _, path := range paths {
		if src := p.source(path); src != nil {
			found = append(found, src)
		}
	}
	return found
}

// compare notes how the options of a file differ.
func (p *ownPass) compare(old, now optiondecl.Result) {
	before, after := docsByKey(old.Options), docsByKey(now.Options)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.regrouped = p.regrouped || !slices.Equal(old.Parts, now.Parts)
	p.reread = p.reread || !reflect.DeepEqual(old.Unread, now.Unread)
	p.moved = p.moved || !reflect.DeepEqual(old.Places, now.Places)
	if p.changed == nil {
		p.changed = map[string]bool{}
	}
	for key, docs := range after {
		if !reflect.DeepEqual(before[key], docs) {
			p.changed[key] = true
		}
	}
	for key := range before {
		if after[key] == nil {
			p.changed[key] = true
		}
	}
}

func docsByKey(docs []options.Doc) map[string][]options.Doc {
	by := make(map[string][]options.Doc, len(docs))
	for _, doc := range docs {
		key := options.Key(doc.Loc)
		by[key] = append(by[key], doc)
	}
	return by
}

// load returns the file that an import of path reads.
func (p *ownPass) load(path string) *optiondecl.Source {
	if name := p.imported(path); name != "" {
		return p.source(name)
	}
	return nil
}

func (p *ownPass) hasImport(path string) bool { return p.imported(path) != "" }

// imported returns the file of the workspace that an import of path reads, or "".
func (p *ownPass) imported(path string) string {
	for _, name := range []string{path, filepath.Join(path, "default.nix")} {
		if p.has(name) {
			return name
		}
	}
	return ""
}

func (p *ownPass) source(path string) *optiondecl.Source {
	p.mu.Lock()
	src, ok := p.kept[path]
	p.mu.Unlock()
	if ok {
		return src
	}
	if file, leave := p.read(path); file != nil {
		if tree, err := file.Tree(p.ctx); err == nil {
			src = &optiondecl.Source{Path: path, Tree: tree}
		}
		leave()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.kept) >= ownKept {
		clear(p.kept)
	}
	p.kept[path] = src
	return src
}

// readChanged looks at the files that changed, and at those that use them if the
// change is on disk. A new helper function also needs a search for its name.
func (p *ownPass) readChanged(stale map[string]bool) {
	fresh := map[string]bool{}
	again := map[string]bool{}
	helpers := map[string]bool{} // that changed
	read := map[string]bool{}    // files that others may have read
	for path, onDisk := range stale {
		old := p.files[path]
		var now *declaringFile
		hash := uint64(0)
		if p.has(path) {
			now, hash = p.look(path, p.makers)
		}
		if old != nil && now != nil && old.hash == hash && (old.saved || !onDisk) {
			continue
		}
		if old != nil {
			for _, name := range old.helpers {
				helpers[name] = onDisk || helpers[name]
			}
		}
		if now == nil {
			delete(p.files, path)
			if old != nil {
				p.compare(old.result, optiondecl.Result{})
			}
		} else {
			for _, name := range now.words() {
				helpers[name] = onDisk || helpers[name]
				if onDisk && !p.makers[name] {
					fresh[name] = true
				}
			}
			if old != nil {
				now.result = old.result
			}
			now.saved = onDisk
			p.files[path], again[path] = now, true
		}
		if onDisk {
			read[path] = true
		}
	}
	for path, file := range p.grow(fresh) {
		again[path] = true
		for _, name := range file.helpers {
			helpers[name] = true
		}
	}
	for path, file := range p.files {
		if slices.ContainsFunc(file.result.Reads, func(name string) bool { return read[name] }) ||
			slices.ContainsFunc(file.result.Wants, func(name string) bool { return helpers[name] }) {
			again[path] = true
		}
	}
	p.extract(slices.Collect(maps.Keys(again)))
}

// joinOptions lists the options of all files, or those in only if it is not nil. An
// option can have several declarations, in modules for different systems for example.
// What they do not agree on is left open.
func joinOptions(files map[string]*declaringFile, only map[string]bool) []options.Doc {
	parts := partsOf(files)
	var docs []options.Doc
	at := map[string]int{}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if parts[path] {
			continue // its options are below those that use it
		}
		for _, doc := range files[path].result.Options {
			key := options.Key(doc.Loc)
			if only != nil && !only[key] {
				continue
			}
			if i, ok := at[key]; ok {
				docs[i] = joinDocs(docs[i], doc)
				continue
			}
			at[key] = len(docs)
			docs = append(docs, doc)
		}
	}
	return docs
}

// partsOf returns the files that others use as submodules.
func partsOf(files map[string]*declaringFile) map[string]bool {
	parts := map[string]bool{}
	for _, file := range files {
		for _, part := range file.result.Parts {
			parts[part] = true
		}
	}
	return parts
}

func joinDocs(a, b options.Doc) options.Doc {
	a.Declarations = slices.Concat(a.Declarations, b.Declarations)
	switch {
	case a.Type == "":
		a.Type = b.Type
	case b.Type != "" && !strings.Contains(a.Type, b.Type):
		a.Type += ", or in another file " + b.Type
	}
	if !strings.Contains(a.Description, b.Description) {
		a.Description = strings.TrimSpace(a.Description + "\n\n" + b.Description)
	}
	if a.Default != b.Default || a.DefaultUnknown != b.DefaultUnknown {
		a.Default, a.DefaultIsMD, a.DefaultUnknown = "", false, true
	}
	if a.Example == "" {
		a.Example, a.ExampleIsMD = b.Example, b.ExampleIsMD
	}
	a.ReadOnly = a.ReadOnly && b.ReadOnly
	return a
}
