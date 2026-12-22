package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/packages"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/static"
	"github.com/wesleybaldwin/nix-lsp/internal/dataset"
	"github.com/wesleybaldwin/nix-lsp/internal/project"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

const (
	corpusWorkers   = 3
	corpusUnitFiles = 200
	corpusMaxRSS    = 2 << 30
	corpusTestdata  = "../../testdata/corpus"
)

// corpusPins names the exact input, so that the counts mean the same on every
// machine. Sample maps a path prefix to n where only every nth file runs, for
// nixpkgs and for thousands of near-identical generated files.
type corpusPins struct {
	Repos  map[string]string `json:"repos"`
	Data   map[string]string `json:"data"`
	Sample map[string]int    `json:"sample"`
}

// corpusAllow holds the number of wrong findings accepted for each code, and
// the findings that are accepted for good, each with its reason.
type corpusAllow struct {
	Baseline map[string]int `json:"baseline"`
	Allow    []struct {
		Path, Code, Reason string
	} `json:"allow"`
}

type corpusFinding struct {
	path string
	syntax.Diagnostic
}

// corpusUnit is a slice of one repository's files, checked by one handler.
type corpusUnit struct {
	repo      string
	workspace project.Workspace
	files     []project.File
}

// TestCorpus publishes diagnostics for every file of a pinned corpus of real
// repositories and fails when a code has more wrong findings than allow.json
// accepts. NIXLS_CORPUS names the corpus directory, which has repos/ and data/.
//
// nix-instantiate decides the syntax-error, missing-syntax, bad-inherit,
// duplicate-binding and unused-binding findings. Every other finding counts as
// wrong, because the corpus is working code.
func TestCorpus(t *testing.T) {
	corpus := os.Getenv("NIXLS_CORPUS")
	if corpus == "" {
		t.Skip("set NIXLS_CORPUS to a corpus directory to run the corpus gate")
	}
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(1200 << 20))
	start := time.Now()

	var pins corpusPins
	var allow corpusAllow
	readCorpusJSON(t, "pins.json", &pins)
	readCorpusJSON(t, "allow.json", &allow)
	optionsIndex, packagesIndex := loadCorpusData(t, corpus, pins)
	units := corpusUnits(t, corpus, pins)
	files := 0
	for _, unit := range units {
		files += len(unit.files)
	}

	oracle := nixOracle{state: t.TempDir()}
	oracle.check(t)
	raw := map[string]int{}
	var wrong []corpusFinding
	var mu sync.Mutex
	inParallel(units, func(unit corpusUnit) {
		h := newCorpusHandler(unit.workspace, optionsIndex, packagesIndex)
		defer h.Close()
		for _, file := range unit.files {
			published := publishCorpusFile(h, file)
			bad := oracle.wrong(file.Path, published)
			rel, _ := filepath.Rel(unit.workspace.Root, file.Path)
			mu.Lock()
			for _, d := range published {
				raw[d.Code]++
			}
			for _, d := range bad {
				wrong = append(wrong, corpusFinding{unit.repo + "/" + rel, d})
			}
			mu.Unlock()
		}
	})

	for _, entry := range allow.Allow {
		kept := slices.DeleteFunc(slices.Clone(wrong), func(f corpusFinding) bool {
			return f.path == entry.Path && f.Code == entry.Code
		})
		if len(kept) == len(wrong) {
			t.Errorf("allow.json: %s in %s matches nothing, so remove it", entry.Code, entry.Path)
		}
		wrong = kept
	}
	slices.SortFunc(wrong, func(a, b corpusFinding) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.Range.Start.Line, b.Range.Start.Line),
			cmp.Compare(a.Range.Start.Character, b.Range.Start.Character))
	})
	byCode := map[string][]corpusFinding{}
	for _, f := range wrong {
		byCode[f.Code] = append(byCode[f.Code], f)
	}
	codes := maps.Clone(raw)
	maps.Copy(codes, allow.Baseline)
	for _, code := range slices.Sorted(maps.Keys(codes)) {
		found, accepted := byCode[code], allow.Baseline[code]
		t.Logf("%-22s published %5d  wrong %5d  accepted %5d", code, raw[code], len(found), accepted)
		if len(found) <= accepted {
			continue
		}
		t.Errorf("%s: %d wrong findings, allow.json accepts %d", code, len(found), accepted)
		for _, f := range found {
			t.Logf("  %s:%d:%d %s", f.path, f.Range.Start.Line+1, f.Range.Start.Character+1, f.Message)
		}
	}

	rss := peakRSS()
	t.Logf("%d files in %d units, %v, peak memory %d MB", files, len(units), time.Since(start).Round(time.Second), rss>>20)
	if rss > corpusMaxRSS {
		t.Errorf("peak memory %d MB, want at most %d MB", rss>>20, corpusMaxRSS>>20)
	}
}

// newCorpusHandler returns a handler that has opened workspace and loaded the
// datasets, which all handlers share.
func newCorpusHandler(workspace project.Workspace, optionsIndex *options.Index, packagesIndex *packages.Index) *Handler {
	h := NewHandler()
	h.options = loadedStore(optionsSpec, optionsIndex)
	h.packages = loadedStore(packagesSpec, packagesIndex)
	h.mu.Lock()
	h.workspace = workspace
	h.mu.Unlock()
	facts.SetWorkspace(h.memo, workspace)
	h.refreshFlakeLock(h.vfs.Snapshot())
	h.refreshGitState()
	return h
}

// loadedStore returns a store that already holds index, as if the user had named
// its file.
func loadedStore[T dataset.Index](spec dataset.Spec[T], index T) *dataset.Store[T] {
	spec.Decode = func(body io.Reader) (T, error) {
		_, err := io.Copy(io.Discard, body)
		return index, err
	}
	store := dataset.New(spec, nil, "", func() {})
	store.WantFile(filepath.Join(corpusTestdata, "pins.json"))
	for store.Snapshot() == nil {
		time.Sleep(time.Millisecond)
	}
	return store
}

// publishCorpusFile runs the publish path for one file and returns what the
// handler stored for it. A failure comes back as a finding.
func publishCorpusFile(h *Handler, file project.File) (published []syntax.Diagnostic) {
	defer func() {
		if r := recover(); r != nil {
			published = []syntax.Diagnostic{{Code: "panic", Message: fmt.Sprint(r)}}
		}
	}()
	err := h.computeFileDiagnostics(context.Background(), h.vfs.Snapshot(), file.URI, file.Path, h.nextGeneration(), true)
	if err != nil {
		return []syntax.Diagnostic{{Code: "publish-failed", Message: err.Error()}}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	published, ok := h.diagnostics[file.URI]
	if !ok {
		return []syntax.Diagnostic{{Code: "publish-failed", Message: "nothing stored"}}
	}
	return published
}

// nixOracle asks nix-instantiate whether source parses. The parser also rejects
// undefined variables and duplicate attributes.
type nixOracle struct{ state string }

func (o nixOracle) accepts(source []byte) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nix-instantiate", "--extra-experimental-features", "pipe-operators", "--parse", "-")
	cmd.Env = append(os.Environ(), "HOME="+o.state, "NIX_STATE_DIR="+o.state)
	cmd.Stdin = bytes.NewReader(source)
	return cmd.Run() == nil
}

// check fails the test if nix-instantiate does not work, since a broken one
// would reject every file and so excuse every finding.
func (o nixOracle) check(t *testing.T) {
	t.Helper()
	if !o.accepts([]byte("let a = 1; in 1 |> (x: a)")) || o.accepts([]byte("b")) {
		t.Fatal("nix-instantiate --parse does not work here")
	}
}

// wrong returns the findings that are not true of the file at path.
func (o nixOracle) wrong(path string, published []syntax.Diagnostic) []syntax.Diagnostic {
	var wrong, rejects, unused []syntax.Diagnostic
	for _, d := range published {
		switch d.Code {
		case "syntax-error", "missing-syntax", static.CodeBadInherit, static.CodeDuplicateBinding:
			rejects = append(rejects, d)
		case static.CodeUnusedBinding:
			unused = append(unused, d)
		default:
			wrong = append(wrong, d)
		}
	}
	if len(rejects)+len(unused) == 0 {
		return wrong
	}
	source, err := os.ReadFile(path)
	if err != nil || !o.accepts(source) {
		return wrong
	}
	wrong = append(wrong, rejects...)
	if len(unused) == 0 || o.accepts(withoutBindings(source, unused)) {
		return wrong
	}
	for _, d := range unused {
		if !o.accepts(withoutBindings(source, []syntax.Diagnostic{d})) {
			wrong = append(wrong, d)
		}
	}
	return wrong
}

var beforeBindingValue = regexp.MustCompile(`^\s*[.=]`)

// withoutBindings renames the bindings the findings point at, or drops the name
// when an inherit makes the binding. Nix rejects the result if one was used,
// unless the use is under a `with`.
func withoutBindings(source []byte, unused []syntax.Diagnostic) []byte {
	tree, err := syntax.Parse(source)
	if err != nil {
		return nil
	}
	unused = slices.Clone(unused)
	slices.SortFunc(unused, func(a, b syntax.Diagnostic) int {
		return cmp.Or(cmp.Compare(b.Range.Start.Line, a.Range.Start.Line),
			cmp.Compare(b.Range.Start.Character, a.Range.Start.Character))
	})
	for i, d := range unused {
		from, to := tree.OffsetAt(d.Range.Start), tree.OffsetAt(d.Range.End)
		name := ""
		if beforeBindingValue.Match(source[to:]) {
			name = "nixls-unused-" + strconv.Itoa(i)
		}
		source = slices.Concat(source[:from], []byte(name), source[to:])
	}
	return source
}

func readCorpusJSON(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(corpusTestdata, name))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func loadCorpusData(t *testing.T, corpus string, pins corpusPins) (*options.Index, *packages.Index) {
	t.Helper()
	read := func(kind string) io.Reader {
		for name, want := range pins.Data {
			if !strings.Contains(name, kind) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(corpus, "data", name))
			if err != nil {
				t.Fatal(err)
			}
			if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != want {
				t.Fatalf("%s is not the pinned file", name)
			}
			return brotli.NewReader(bytes.NewReader(data))
		}
		t.Fatalf("pins.json names no %s data", kind)
		return nil
	}
	optionsIndex, err := options.Parse(read("options"))
	if err != nil {
		t.Fatal(err)
	}
	packagesIndex, err := packages.ParseStream(read("packages"))
	if err != nil {
		t.Fatal(err)
	}
	return optionsIndex, packagesIndex
}

// corpusUnits checks each repository against its pin and splits its files into
// units, the largest repositories first so that no worker finishes late.
func corpusUnits(t *testing.T, corpus string, pins corpusPins) []corpusUnit {
	t.Helper()
	var mu sync.Mutex
	var units []corpusUnit
	inParallel(slices.Sorted(maps.Keys(pins.Repos)), func(repo string) {
		root := filepath.Join(corpus, "repos", repo)
		head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
		if err != nil || strings.TrimSpace(string(head)) != pins.Repos[repo] {
			t.Errorf("%s is not at the pinned commit (%v)", repo, err)
			return
		}
		workspace, err := project.Discover(root)
		if err != nil {
			t.Errorf("%s: %v", repo, err)
			return
		}
		files, seen := []project.File(nil), map[string]int{}
		for _, file := range workspace.Files {
			keep, rel := true, strings.TrimPrefix(file.Path, filepath.Join(corpus, "repos")+"/")
			for prefix, n := range pins.Sample {
				if strings.HasPrefix(rel, prefix) {
					keep = seen[prefix]%n == 0
					seen[prefix]++
				}
			}
			if keep {
				files = append(files, file)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for part := range slices.Chunk(files, corpusUnitFiles) {
			units = append(units, corpusUnit{repo, workspace, part})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	slices.SortFunc(units, func(a, b corpusUnit) int {
		return cmp.Or(cmp.Compare(len(b.workspace.Files), len(a.workspace.Files)),
			cmp.Compare(a.files[0].Path, b.files[0].Path))
	})
	return units
}

// inParallel runs work for each item on a few goroutines.
func inParallel[T any](items []T, work func(T)) {
	queue := make(chan T, len(items))
	for _, item := range items {
		queue <- item
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(corpusWorkers, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for item := range queue {
				work(item)
			}
		})
	}
	wg.Wait()
}

// peakRSS returns the most memory this process has used, in bytes. It includes
// tree-sitter's memory, which Go's own limit does not see. It is 0 off Linux.
func peakRSS() int {
	status, _ := os.ReadFile("/proc/self/status")
	_, rest, _ := strings.Cut(string(status), "VmHWM:")
	var kb int
	fmt.Sscan(rest, &kb)
	return kb << 10
}
