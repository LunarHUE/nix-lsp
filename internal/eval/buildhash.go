package eval

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// buildhash.go computes the hash of a package's downloaded dependencies. It finds
// the package by where its attributes are written, takes the derivation that
// downloads them, gives that a wrong hash, and reads the right one from nix's
// complaint. The evaluation runs in the engine's child. The download is a command
// of its own, so the child answers other questions meanwhile.

const (
	// buildTimeout bounds everything after the click.
	buildTimeout = 10 * time.Minute
	// stopWait is how long nix may take to stop its builders before it is killed.
	stopWait = 5 * time.Second
	// maxBuildOutput is how much of the end of nix's output is kept.
	maxBuildOutput = 256 << 10
	// largeSet is the size of a set in which only the likely names are looked at.
	largeSet = 1000
	// batch is how many packages one question looks at.
	batch = 32
	// maxDownloads bounds the packages that are compared when several share a hash.
	maxDownloads = 4

	wrongHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
)

// hashLibrary is the Nix side.
//
//	set    is the packages of one output for one system.
//	pick and inputs make the lists of packages that match looks at.
//	match  returns the packages with an attribute written at one of the marks, and
//	       the file. It compares positions, because names say nothing about where a
//	       package is defined. vendorHash itself has a position in nixpkgs.
//	fix    returns the derivation that downloads the dependencies, with a wrong hash.
//
// npm's download does not check certificates when it already knows a hash, because
// the hash protects it. Here the result becomes the hash, so ca puts them back.
//
// Nix does not download a source again that it has under the old hash, although the
// version changed. source is the same download under another name, which it has not.
var hashLibrary = strings.Join(strings.Fields(`
let
  b = builtins;
  try = v: b.tryEval (b.deepSeq v v);
  plain = b.unsafeDiscardStringContext;
  set = out: sys: if b.isAttrs out && b.hasAttr sys out then b.getAttr sys out else { };
  names = s: if b.isAttrs s then b.attrNames s else [ ];
  pick = s: map (n: b.getAttr n s);
  inputs = s: n: let p = b.getAttr n s; in (p.nativeBuildInputs or [ ]) ++ (p.buildInputs or [ ]);
  size = b.length;

  written = marks: p:
    if !(b.isAttrs p) then [ ]
    else b.concatMap
      (m: let at = b.unsafeGetAttrPos m.name p; in
        if at != null && at.line == m.line && at.column == m.column then [ (plain at.file) ] else [ ])
      marks;
  match = pool: a:
    b.concatMap
      (i: let r = try (written a.marks (b.elemAt pool i)); in
        if r.success && r.value != [ ] then [ { index = i; files = r.value; } ] else [ ])
      (b.genList (i: a.start + i) a.count);

  download = attr: p:
    if attr == "vendorHash" then p.goModules or p.go-modules or null
    else if attr == "cargoHash" then p.cargoDeps.vendorStaging or p.cargoDeps or null
    else p.npmDeps or null;
  ca = d:
    let root = b.head (b.split "/pkgs/" (b.unsafeGetAttrPos "outputHash" d).file); in
    "${(import root { system = d.system; config = { }; overlays = [ ]; }).cacert}/etc/ssl/certs/ca-bundle.crt";
  verified = d: o:
    if (o.env or { }) ? SSL_CERT_FILE then { env = o.env // { SSL_CERT_FILE = ca d; }; }
    else if o ? SSL_CERT_FILE then { SSL_CERT_FILE = ca d; }
    else { };
  source = s:
    if !(b.isAttrs s && s ? outputHash && s ? overrideAttrs) then { }
    else {
      source = plain s.outPath;
      sourceDrv = plain (s.overrideAttrs (o: {
        name = "nixls-check-" + b.substring 0 32 (b.hashString "sha256" (plain s.drvPath));
      })).drvPath;
    };
  fix = pool: a:
    let
      p = b.elemAt pool a.index;
      d = download a.attr p;
      s = b.tryEval (let v = source (p.src or null); in b.deepSeq v v);
    in
    if !(b.isAttrs d && d ? outputHash && d ? overrideAttrs) then { }
    else {
      hash = if b.isString d.outputHash then plain d.outputHash else "";
      drv = plain (d.overrideAttrs (o: { outputHash = a.wrong; outputHashAlgo = "sha256"; } // verified d o)).drvPath;
    } // (if s.success then s.value else { });
in
{ inherit set names pick inputs size match fix; }
`), " ")

const (
	hashLibName = "nixls__hash"
	outName     = "nixls__out_"
)

// packageKinds are the outputs that hold packages, in the order of the search.
var packageKinds = []string{"packages", "legacyPackages", "checks"}

// Mark is where an attribute of the package is written.
type Mark struct {
	Name string `json:"name"`
	// Line and Column start at 1. Column counts bytes.
	Line   int `json:"line"`
	Column int `json:"column"`
}

// HashQuery says which hash BuildHash computes.
type HashQuery struct {
	Attr string // vendorHash, cargoHash or npmDepsHash
	// Written is the hash in the file now. Known is false when it is computed there.
	Written string
	Known   bool
	// File holds the hash. No part of the path is a symbolic link.
	File string
	// Marks are the attributes that stand next to the hash.
	Marks []Mark
	// Likely are names the package may have in the flake's outputs. They come first.
	Likely []string
	// Single is set when the text can only define one package, so that the search
	// can end at the first.
	Single bool
	// Host is the configuration whose packages come last, if any.
	Host Host
}

// System is the name nix has for this machine.
func System() string {
	cpu, ok := map[string]string{"amd64": "x86_64", "arm64": "aarch64", "386": "i686"}[runtime.GOARCH]
	if !ok {
		cpu = runtime.GOARCH
	}
	return cpu + "-" + runtime.GOOS
}

// Tracked reports whether nix can see the file at path, which it cannot when the
// flake is in git and git does not know the file.
func (e *Engine) Tracked(ctx context.Context, path string) bool {
	src := findSource(ctx, e.cfg.Root)
	rel, err := filepath.Rel(src.top, path)
	if !src.git || err != nil || !filepath.IsLocal(rel) {
		return true
	}
	out, err := git(ctx, src.top, "--literal-pathspecs", "ls-files", "-z", "--", rel)
	return err != nil || out != ""
}

// download is what one package needs. Source is where its source is in the store,
// and SourceDrv downloads that again.
type download struct {
	Hash      string `json:"hash"`
	Drv       string `json:"drv"`
	Source    string `json:"source"`
	SourceDrv string `json:"sourceDrv"`
}

// BuildHash downloads the dependencies of the package that q describes and returns
// their sha256. It builds nothing else. Nothing is kept, and everything it started
// ends with ctx.
func (e *Engine) BuildHash(ctx context.Context, q HashQuery) ([]byte, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, buildTimeout, errors.New("it took longer than "+buildTimeout.String()))
	defer cancel()
	defer context.AfterFunc(e.ctx, cancel)()

	downloads, err := e.findDownloads(ctx, q)
	if err != nil {
		return nil, stopped(ctx, err)
	}
	var digest []byte
	for _, d := range downloads {
		got, err := e.compute(ctx, q.Attr, d)
		if err != nil {
			return nil, stopped(ctx, err)
		}
		if digest != nil && string(got) != string(digest) {
			return nil, fmt.Errorf("several packages use this %s, but they need different ones. Give each package its own", q.Attr)
		}
		digest = got
	}
	return digest, nil
}

// stopped says that the time was up, if that is why err came.
func stopped(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.Cause(ctx)
	}
	return err
}

// findDownloads runs the search in the child. It does not use ask, because the
// answer is of no use later and the work must end with ctx.
func (e *Engine) findDownloads(ctx context.Context, q HashQuery) ([]download, error) {
	type result struct {
		downloads []download
		err       error
	}
	st := e.now(ctx)
	done := make(chan result, 1)
	go func() {
		downloads, err := run(e, st, priorityPreview, func(within context.Context, s *session) ([]download, error) {
			defer yieldTo(ctx, s)()
			found, err := (&hashSearch{ctx: within, caller: ctx, s: s, q: q}).run()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return found, err
		})
		done <- result{downloads, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		var failure *Error
		if errors.As(r.err, &failure) {
			return nil, errors.New("the flake does not evaluate: " + failure.Message)
		}
		return r.downloads, r.err
	}
}

// yieldTo also interrupts the session's questions when ctx ends, until the function
// it returns is called.
func yieldTo(ctx context.Context, s *session) (stop func()) {
	wanted, either, over := s.yield, make(chan struct{}), make(chan struct{})
	s.yield = either
	go func() {
		select {
		case <-wanted:
		case <-ctx.Done():
		case <-over:
			return
		}
		close(either)
	}()
	return func() { close(over) }
}

// hashSearch looks for the packages of a HashQuery.
type hashSearch struct {
	ctx, caller context.Context
	s           *session
	q           HashQuery
	found       []download
	failure     *Error // why some package could not be looked at
	unknown     bool   // the package is there, but not the download
}

func (h *hashSearch) ask(result any, function string, args ...string) error {
	if err := h.caller.Err(); err != nil {
		return err
	}
	return h.s.ask(h.ctx, hashLibName+"."+function+" "+strings.Join(args, " "), result)
}

// noted keeps a mistake in the user's files for the message, and returns every
// other error.
func (h *hashSearch) noted(err error) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	if h.failure == nil || h.failure.File != h.q.File {
		h.failure = failure
	}
	return nil
}

func (h *hashSearch) run() ([]download, error) {
	h.s.define(hashLibName, hashLibrary)
	set := func(kind string) string {
		// The second line fails when the flake has no such output.
		h.s.define(outName+kind, "{ }")
		h.s.define(outName+kind, kind)
		return "(" + hashLibName + ".set " + outName + kind + " " + nixArgument(System()) + ")"
	}
	for _, kind := range packageKinds {
		if err := h.packages(set(kind)); err != nil || len(h.found) > 0 {
			return h.found, err
		}
	}
	shells := set("devShells")
	var names []string
	if err := h.noted(h.ask(&names, "names", shells)); err != nil {
		return nil, err
	}
	for _, name := range names[:min(len(names), largeSet)] {
		if err := h.list("(" + hashLibName + ".inputs " + shells + " " + nixArgument(name) + ")"); err != nil {
			return nil, err
		}
	}
	if len(h.found) == 0 && h.q.Host.valid() {
		if err := h.list("(" + libName + ".installed " + h.q.Host.expr() + ")"); err != nil {
			return nil, err
		}
	}
	switch where := "packages." + System(); {
	case len(h.found) > 0:
		return h.found, nil
	case h.unknown:
		return nil, fmt.Errorf("the package has no download that belongs to this %s, so change it by hand", h.q.Attr)
	case h.failure != nil:
		return nil, fmt.Errorf("no package that evaluates uses this %s. Fix this first: %s", h.q.Attr, h.failure.Message)
	default:
		return nil, fmt.Errorf("no package of this flake uses this %s. Add the package to %s in flake.nix and save it first", h.q.Attr, where)
	}
}

// packages looks through one set, at the likely names first.
func (h *hashSearch) packages(set string) error {
	var names []string
	if err := h.noted(h.ask(&names, "names", set)); err != nil {
		return err
	}
	var likely, others []string
	for _, name := range names {
		if slices.Contains(h.q.Likely, name) {
			likely = append(likely, name)
		} else if len(names) <= largeSet {
			others = append(others, name)
		}
	}
	for _, names := range [][]string{likely, others} {
		for part := range slices.Chunk(names, batch) {
			if err := h.match("("+hashLibName+".pick "+set+" "+nixArgument(part)+")", 0, len(part)); err != nil {
				return err
			}
		}
		if h.q.Single && len(h.found) > 0 {
			break
		}
	}
	return nil
}

// list looks through a list of packages.
func (h *hashSearch) list(pool string) error {
	size := 0
	if err := h.noted(h.ask(&size, "size", pool)); err != nil {
		return err
	}
	for start := 0; start < size; start += batch {
		if err := h.match(pool, start, min(batch, size-start)); err != nil {
			return err
		}
	}
	return nil
}

// match looks at count packages of pool. One that fails in a way Nix code cannot
// catch fails the whole question, so then each half is asked about alone.
func (h *hashSearch) match(pool string, start, count int) error {
	var matches []struct {
		Index int      `json:"index"`
		Files []string `json:"files"`
	}
	err := h.ask(&matches, "match", pool, nixArgument(map[string]any{"marks": h.q.Marks, "start": start, "count": count}))
	var failure *Error
	if errors.As(err, &failure) && count > 1 {
		half := count / 2
		if err := h.match(pool, start, half); err != nil {
			return err
		}
		return h.match(pool, start+half, count-half)
	}
	if err := h.noted(err); err != nil {
		return err
	}
	for _, m := range matches {
		if !slices.ContainsFunc(m.Files, func(name string) bool { return h.s.files.local(name) == h.q.File }) {
			continue
		}
		var d download
		if err := h.ask(&d, "fix", pool, nixArgument(map[string]any{"index": m.Index, "attr": h.q.Attr, "wrong": wrongHash})); err != nil {
			if errors.As(err, &failure) {
				return errors.New("the package does not evaluate: " + failure.Message)
			}
			return err
		}
		switch {
		case d.Drv == "":
			h.unknown = true
		case h.q.Known && d.Hash != h.q.Written:
			// Something replaces the hash of this package, so it needs another one.
		case !slices.ContainsFunc(h.found, func(other download) bool { return other.Drv == d.Drv }):
			if h.found = append(h.found, d); len(h.found) > maxDownloads {
				return fmt.Errorf("more than %d packages use this %s. Give each package its own", maxDownloads, h.q.Attr)
			}
		}
	}
	return nil
}

// compute downloads the dependencies in d and returns their hash.
func (e *Engine) compute(ctx context.Context, attr string, d download) ([]byte, error) {
	stale := fmt.Errorf("the hash of the source does not match its download. Update the source hash first, then %s", attr)
	if _, err := os.Lstat(d.Source); err == nil && d.SourceDrv != "" {
		out, built, err := e.build(ctx, d.SourceDrv)
		if err != nil {
			return nil, err
		}
		if !built {
			if len(mismatches(out)) > 0 {
				return nil, stale
			}
			return nil, errors.New("the source could not be downloaded: " + buildFailure(out))
		}
	}
	out, built, err := e.build(ctx, d.Drv)
	if err != nil {
		return nil, err
	}
	found := mismatches(out)
	switch {
	case built:
		return nil, errors.New("nix accepted a wrong hash, so the right one is not known")
	case len(found) == 0:
		return nil, errors.New("the dependencies could not be downloaded: " + buildFailure(out))
	case slices.ContainsFunc(found, func(m mismatch) bool { return m.drv != d.Drv }):
		return nil, stale
	case len(found) > 1 || found[0].specified != wrongHash:
		return nil, errors.New("nixls cannot read what nix said about the hash")
	}
	digest, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(found[0].got, "sha256-"))
	if err != nil || len(digest) != 32 {
		return nil, errors.New("nixls cannot read what nix said about the hash")
	}
	return digest, nil
}

var drvPath = regexp.MustCompile(`^/[^\s^!*"']*/[0-9a-z]{32}-[\w+.?=-]+\.drv$`)

// build builds one derivation. It returns the end of what nix said and whether the
// build succeeded. The error is only for a build that did not run to its end.
func (e *Engine) build(ctx context.Context, drv string) (said string, ok bool, err error) {
	if !drvPath.MatchString(drv) {
		return "", false, errors.New("nix gave no usable name for the download")
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	args := append([]string{"build", "--no-link", "--option", "log-lines", "5"}, buildFlags...)
	cmd := exec.Command(e.cfg.Nix, append(args, drv+"^*")...)
	cmd.Dir = "/"
	cmd.Env = nixEnv(e.cfg.DataDir)
	cmd.WaitDelay = killWait
	isolate(cmd)
	var out tail
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return "", false, err
	}
	restrain(cmd.Process.Pid, 0)
	exited, killed := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(killed)
		// A builder is not in nix's process group. Only nix can stop it.
		interrupt(cmd)
		select {
		case <-exited:
		case <-time.After(stopWait):
		}
		killGroup(cmd)
	})
	err = cmd.Wait()
	close(exited)
	if !stop() {
		<-killed
		return "", false, ctx.Err()
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return "", false, err
	}
	return out.String(), err == nil, nil
}

// tail keeps the last lines written to it.
type tail struct {
	kept []byte
	cut  bool
}

func (t *tail) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > maxBuildOutput {
		p, t.cut = p[len(p)-maxBuildOutput:], true
	}
	if over := len(t.kept) + len(p) - maxBuildOutput; over > 0 {
		t.kept, t.cut = t.kept[:copy(t.kept, t.kept[over:])], true
	}
	t.kept = append(t.kept, p...)
	return n, nil
}

// String leaves out a first line whose start is gone. It could look like another.
func (t *tail) String() string {
	text := string(t.kept)
	if t.cut {
		_, text, _ = strings.Cut(text, "\n")
	}
	return plain(text)
}

// mismatch is nix's complaint about one download.
type mismatch struct{ drv, specified, got string }

// A builder's own output has "> " in front, so it cannot look like these.
var (
	mismatchLine = regexp.MustCompile(`^error: hash mismatch in fixed-output derivation '([^']+)':$`)
	hashLine     = regexp.MustCompile(`^\s+(specified|got):\s+(\S+)$`)
)

// mismatches reads the complaints in nix's output. It leaves out repeated ones.
func mismatches(text string) []mismatch {
	var found []mismatch
	in := false
	for _, line := range strings.Split(text, "\n") {
		if m := mismatchLine.FindStringSubmatch(line); m != nil {
			found, in = append(found, mismatch{drv: m[1]}), true
			continue
		}
		// Some versions have more lines between these, all of them indented.
		if in = in && strings.HasPrefix(line, " "); !in {
			continue
		}
		if m := hashLine.FindStringSubmatch(line); m != nil {
			last := &found[len(found)-1]
			if m[1] == "got" {
				last.got, in = m[2], false
			} else {
				last.specified = m[2]
			}
		}
	}
	slices.SortFunc(found, func(a, b mismatch) int { return strings.Compare(a.drv+a.specified+a.got, b.drv+b.specified+b.got) })
	return slices.Compact(found)
}

var logLine = regexp.MustCompile(`^\s+> *(\S.*)$`)

// buildFailure is one line on why a build failed: the last line of the builder, or
// else nix's own message.
func buildFailure(text string) string {
	message := ""
	for _, line := range strings.Split(text, "\n") {
		if m := logLine.FindStringSubmatch(line); m != nil {
			message = strings.TrimSpace(m[1])
		}
	}
	if message == "" {
		return parseError(text, files{}).Message
	}
	if secretText(message) {
		return "the message may hold a secret"
	}
	return cut(message, 200)
}
