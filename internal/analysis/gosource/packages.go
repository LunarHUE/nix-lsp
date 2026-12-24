package gosource

import (
	"bytes"
	"context"
	gobuild "go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

const (
	// maxPackages bounds the packages that one build may visit.
	maxPackages = 2000
	// maxCached bounds the files in a Cache.
	maxCached = 20000
	// settled is how old a file must be to be cached. A newer one can change again
	// without another time.
	settled = 100 * time.Millisecond
)

// Disk reads the files that the check needs.
type Disk interface {
	ReadDir(dir string) ([]fs.DirEntry, error)
	Stat(path string) (fs.FileInfo, error)
	ReadFile(path string) ([]byte, error)
}

// OS is the Disk of the system.
type OS struct{}

func (OS) ReadDir(dir string) ([]fs.DirEntry, error) { return os.ReadDir(dir) }
func (OS) Stat(path string) (fs.FileInfo, error)     { return os.Stat(path) }
func (OS) ReadFile(path string) ([]byte, error)      { return vfs.ReadRegular(path) }

// Cache keeps the imports of Go files. It is safe for concurrent use.
type Cache struct {
	Disk Disk

	mu    sync.Mutex
	files map[cacheKey]cached
}

type cacheKey struct{ path, tags string }

type cached struct {
	size int64
	time time.Time
	goFile
}

// goFile is what the check needs of a Go file.
type goFile struct {
	imports []string
	targets targets // that compile it
	broken  bool    // it cannot be read, so nothing is known
}

// targets is a set of the systems a build may be for.
type targets uint8

const (
	amd64 targets = 1 << iota
	arm64
	amd64NoCgo
	arm64NoCgo
	allTargets = 1<<iota - 1
)

func (c *Cache) file(path string, tags []string) goFile {
	info, err := c.Disk.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return goFile{broken: true}
	}
	key := cacheKey{path, strings.Join(tags, " ")}
	c.mu.Lock()
	known, ok := c.files[key]
	c.mu.Unlock()
	if ok && known.size == info.Size() && known.time.Equal(info.ModTime()) {
		return known.goFile
	}
	content, err := c.Disk.ReadFile(path)
	if err != nil {
		return goFile{broken: true}
	}
	file := parse(path, content, tags)
	if time.Since(info.ModTime()) >= settled {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.files == nil || len(c.files) >= maxCached {
			c.files = map[cacheKey]cached{}
		}
		c.files[key] = cached{info.Size(), info.ModTime(), file}
	}
	return file
}

func parse(name string, content []byte, tags []string) goFile {
	parsed, err := parser.ParseFile(token.NewFileSet(), name, content, parser.ImportsOnly)
	if err != nil {
		return goFile{broken: true}
	}
	var file goFile
	usesC := false
	for _, spec := range parsed.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return goFile{broken: true}
		}
		usesC = usesC || target == "C"
		file.imports = append(file.imports, target)
	}
	for i, target := range []targets{amd64, arm64, amd64NoCgo, arm64NoCgo} {
		at := gobuild.Default
		at.GOOS, at.GOARCH = "linux", []string{"amd64", "arm64"}[i%2]
		at.CgoEnabled, at.BuildTags = i < 2, tags
		at.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }
		built, err := at.MatchFile(filepath.Split(name))
		if err != nil {
			return goFile{broken: true}
		}
		if built && (at.CgoEnabled || !usesC) {
			file.targets |= target
		}
	}
	return file
}

// module is what a go.mod says.
type module struct {
	path string
	// others are the modules it names whose path starts with its own. Their packages
	// are not in this directory.
	others []string
}

func readModule(content []byte) (m module) {
	var words []string
	for line := range strings.Lines(string(content)) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		for i, word := range fields {
			fields[i] = strings.Trim(word, "\"`")
		}
		if len(fields) == 2 && fields[0] == "module" && m.path == "" {
			m.path = fields[1]
			continue
		}
		words = append(words, fields...)
	}
	for _, word := range words {
		if m.path != "" && strings.HasPrefix(word, m.path+"/") {
			m.others = append(m.others, word)
		}
	}
	return m
}

// dir returns the directory of a package of m, relative to that of m. It leaves out
// those that go does not look into on its own, which often hold generated code.
func (m module) dir(imported string) (string, bool) {
	rel, ok := strings.CutPrefix(imported, m.path+"/")
	if imported == m.path {
		return ".", true
	}
	if !ok || path.Clean(rel) != rel || slices.ContainsFunc(m.others, func(other string) bool {
		return imported == other || strings.HasPrefix(imported, other+"/")
	}) {
		return "", false
	}
	return rel, !slices.ContainsFunc(strings.Split(rel, "/"), func(name string) bool {
		return name == "vendor" || name == "testdata" || name[0] == '_' || name[0] == '.'
	})
}

// missingPackage is a directory that the source has no Go file of.
type missingPackage struct {
	dir, importer string
	files         []string // its Go files
}

// goPackage is one directory of the module.
type goPackage struct {
	needed    targets // that need it
	imports   map[string]targets
	importers []string
	missing   bool
	files     []string
}

// missing follows the imports from the commands of b and returns the packages that the
// source leaves out, sorted. It goes on through those, since all of them must be added.
func (b *goBuild) missing(ctx context.Context, files *Cache) ([]missingPackage, error) {
	content, err := files.Disk.ReadFile(b.path("go.mod"))
	mod := readModule(content)
	if err != nil || mod.path == "" || b.files.has("go.mod") == no {
		return nil, ctx.Err()
	}
	wanted := targets(amd64 | arm64)
	if b.cgoOff {
		wanted = allTargets
	}
	nested := map[string]bool{".": false}
	var isNested func(dir string) bool
	isNested = func(dir string) bool {
		answer, known := nested[dir]
		if !known {
			_, err := files.Disk.Stat(b.path(path.Join(dir, "go.mod")))
			answer = err == nil || isNested(path.Dir(dir))
			nested[dir] = answer
		}
		return answer
	}

	packages := map[string]*goPackage{}
	var queue []string
	need := func(dir string, by targets) *goPackage {
		p := packages[dir]
		if p == nil {
			p = b.read(dir, mod, files, wanted)
			packages[dir] = p
		}
		if p.needed|by != p.needed {
			p.needed |= by
			queue = append(queue, dir)
		}
		return p
	}
	for _, dir := range b.commands {
		if isNested(dir) {
			return nil, nil
		}
		need(dir, wanted)
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(packages) > maxPackages {
			return nil, nil
		}
		from := queue[0]
		queue = queue[1:]
		p := packages[from]
		for dir, by := range p.imports {
			if by &= p.needed; by == 0 || isNested(dir) {
				continue
			}
			if to := need(dir, by); !slices.Contains(to.importers, from) {
				to.importers = append(to.importers, from)
			}
		}
	}
	var found []missingPackage
	for dir, p := range packages {
		if p.missing && p.needed == wanted && len(p.importers) > 0 {
			found = append(found, missingPackage{dir, slices.Min(p.importers), p.files})
		}
	}
	slices.SortFunc(found, func(a, b missingPackage) int { return strings.Compare(a.dir, b.dir) })
	return found, ctx.Err()
}

// read reads the package in dir. Its imports are those of the files that the source has
// for certain, or of all files when it has none.
func (b *goBuild) read(dir string, mod module, files *Cache, wanted targets) *goPackage {
	p := &goPackage{imports: map[string]targets{}}
	entries, err := files.Disk.ReadDir(b.path(dir))
	if err != nil {
		return p
	}
	all, sure := map[string]targets{}, map[string]targets{}
	var built targets
	included := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel := path.Join(dir, name)
		file, has := files.file(b.path(rel), b.tags), b.files.has(rel)
		compiled := file.targets & wanted
		if has != no && (file.broken || compiled != 0) {
			included = true
		}
		if compiled == 0 {
			continue
		}
		built |= compiled
		p.files = append(p.files, rel)
		for _, imported := range file.imports {
			if to, ok := mod.dir(imported); ok {
				all[to] |= compiled
				if has == yes {
					sure[to] |= compiled
				}
			}
		}
	}
	p.missing = !included && built == wanted
	p.imports = sure
	if p.missing {
		p.imports = all
	}
	return p
}
