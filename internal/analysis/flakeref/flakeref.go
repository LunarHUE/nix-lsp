// Package flakeref finds where files that are not Nix code name an output of a flake
// in the same repository, as in `nix build .#hello`. It reads shell scripts, GitHub
// workflows, Makefiles, justfiles, .envrc files and Markdown.
//
// It works on text alone and never touches the disk. A name that a variable is part of
// gives no answer, and neither does a place that nobody can tell.
package flakeref

import (
	"bytes"
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
)

// AnySystem is the name of a system that only running the command tells.
const AnySystem = outputs.AnySystem

// Kind says what a command looks for, which decides where Nix looks for a name.
type Kind int

const (
	// Any is for a command that is not known. All kinds must agree on the output.
	Any Kind = iota
	Package
	Shell
	App
	Template
	NixOS
	Darwin
	Home
	// Literal takes the names as they are.
	Literal
)

// Span is a part of a file, in bytes.
type Span struct{ Start, End int }

// Ref is one use of an output.
type Ref struct {
	// Names is the path after the `#`, up to the first name that is not certain. One
	// that stands for a system is AnySystem.
	Names  []string
	Ranges []Span
	Kind   Kind
	System string // given with --system
	// Absolute is set for `.#.a.b`, which is not looked up below any other name.
	Absolute bool
	// Dir is the directory of the flake. It starts at the top of the repository if
	// Sure is set, and otherwise at a directory that the file does not tell.
	Dir  string
	Sure bool
	// Exact is set for `path:`, which does not look for a flake above Dir.
	Exact bool
}

// format is a kind of file.
type format int

const (
	unknownFormat format = iota
	shellFormat
	envrcFormat
	makeFormat
	justFormat
	workflowFormat
	markdownFormat
	// maybeShell is for a file without an extension, whose first line says more.
	maybeShell
)

func formatOf(name string) format {
	base := path.Base(name)
	switch base {
	case ".envrc":
		return envrcFormat
	case "Makefile", "makefile", "GNUmakefile":
		return makeFormat
	case "justfile", "Justfile", ".justfile":
		return justFormat
	}
	switch path.Ext(base) {
	case ".sh", ".bash":
		return shellFormat
	case ".mk":
		return makeFormat
	case ".just":
		return justFormat
	case ".md", ".mdx", ".markdown":
		return markdownFormat
	case ".yml", ".yaml":
		if _, ok := workflowTop(name); ok {
			return workflowFormat
		}
	case "":
		return maybeShell
	}
	return unknownFormat
}

// Reads reports whether Read may find something in a file with this name, which has
// forward slashes.
func Reads(name string) bool { return formatOf(name) != unknownFormat }

// Read returns the uses in a file, in order. name is its path from the top of the
// repository, with forward slashes.
func Read(name string, content []byte) []Ref {
	if !bytes.Contains(content, []byte("#")) || len(content) > 1<<30 {
		return nil
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return nil // not a text, and a word has another use for this byte
	}
	t, here := text{b: content}, place{ok: true, sure: true, dir: path.Dir(name)}
	anywhere := place{ok: true, dir: "."}
	var refs []Ref
	switch formatOf(name) {
	case shellFormat, maybeShell:
		shell, known := interpreter(content)
		if known && !shell || !known && formatOf(name) == maybeShell {
			return nil
		}
		refs = runScript(t, scope{cwd: anywhere, self: place{ok: true, sure: true, dir: name}})
	case envrcFormat:
		refs = runScript(t, scope{cwd: here, self: place{ok: true, sure: true, dir: name}, direnv: true})
	case makeFormat:
		if path.Ext(name) == ".mk" {
			here = anywhere // it belongs to whoever includes it
		}
		refs = readMake(t, here)
	case justFormat:
		if path.Ext(name) == ".just" {
			here = anywhere
		}
		refs = readJust(t, here)
	case workflowFormat:
		top, _ := workflowTop(name)
		refs = readWorkflow(t, place{ok: true, sure: true, dir: top})
	case markdownFormat:
		refs = readMarkdown(t, anywhere)
	}
	slices.SortStableFunc(refs, func(a, b Ref) int { return cmp.Compare(a.Ranges[0].Start, b.Ranges[0].Start) })
	return slices.CompactFunc(refs, func(a, b Ref) bool { return a.Ranges[0] == b.Ranges[0] })
}

// interpreter reads the `#!` line. known is false if there is none.
func interpreter(content []byte) (shell, known bool) {
	line, _, _ := bytes.Cut(content, []byte("\n"))
	if !bytes.HasPrefix(line, []byte("#!")) {
		return false, false
	}
	for _, word := range strings.Fields(string(line[2:])) {
		if base := path.Base(word); base != "env" && !strings.HasPrefix(base, "-") {
			return isShell(base), true
		}
	}
	return false, true
}

func isShell(program string) bool {
	return slices.Contains([]string{"bash", "sh", "zsh", "dash", "ksh"}, program)
}

// workflowTop returns the directory that has the .github directory of a workflow or
// an action. That is where their commands run.
func workflowTop(name string) (string, bool) {
	parts := strings.Split(name, "/")
	for i := len(parts) - 3; i >= 0; i-- {
		if parts[i] != ".github" && parts[i] != ".forgejo" && parts[i] != ".gitea" {
			continue
		}
		file := parts[len(parts)-1]
		workflow := parts[i+1] == "workflows" && i+3 == len(parts)
		action := parts[i+1] == "actions" && (file == "action.yml" || file == "action.yaml")
		return path.Join(append([]string{"."}, parts[:i]...)...), workflow || action
	}
	return "", false
}

// text is a part of a file, from which comments, indentation and the like may be gone.
// at has the place of each byte in the file, and is nil for the whole file.
type text struct {
	b  []byte
	at []int32
}

func (t text) pos(i int) int {
	if t.at == nil {
		return i
	}
	return int(t.at[i])
}

func (t text) slice(from, to int) text {
	if t.at != nil {
		return text{t.b[from:to], t.at[from:to]}
	}
	part := text{b: t.b[from:to], at: make([]int32, to-from)}
	for i := range part.at {
		part.at[i] = int32(from + i)
	}
	return part
}

func (t *text) add(from text, start, end int) {
	for i := start; i < end; i++ {
		t.b, t.at = append(t.b, from.b[i]), append(t.at, int32(from.pos(i)))
	}
}

func (t *text) insert(s string, at int) {
	for i := range len(s) {
		t.b, t.at = append(t.b, s[i]), append(t.at, int32(at))
	}
}

// line returns the end of the line at i, without its line break, and the start of the
// next one.
func (t text) line(i int) (end, next int) {
	n := bytes.IndexByte(t.b[i:], '\n')
	if n < 0 {
		return len(t.b), len(t.b)
	}
	end = i + n
	if end > i && t.b[end-1] == '\r' {
		return end - 1, i + n + 1
	}
	return end, i + n + 1
}

// place is a path in the repository. Without sure, it starts at a directory that
// nobody knows. The zero place is one that cannot be told at all.
type place struct {
	ok, sure bool
	dir      string
}

func (p place) join(rel string) place {
	dir := path.Join(p.dir, rel)
	if !p.ok || dir == ".." || strings.HasPrefix(dir, "../") {
		return place{}
	}
	p.dir = dir
	return p
}

// top is the top of the repository that p is in.
func (p place) top() place { return place{ok: p.ok, sure: true, dir: "."} }

// word is one word of a command. A 0 in b stands for something that only running the
// command tells, and holes has one entry for each.
type word struct {
	text
	quoted bool    // any part of it is
	holes  []place // the path that it stands for, if that is known
}

func (w word) String() string { return string(w.b) }

func (w word) literal() bool { return len(w.holes) == 0 }

// path returns the place that w stands for, in a command that runs in cwd.
func (w word) path(cwd place) place {
	if len(w.b) == 0 || len(w.holes) > 1 || bytes.ContainsAny(w.b, "*?{[<>\\\n") {
		return place{}
	}
	if len(w.holes) == 0 {
		if w.b[0] == '/' || w.b[0] == '~' {
			return place{}
		}
		return cwd.join(string(w.b))
	}
	if w.b[0] != 0 || len(w.b) > 1 && w.b[1] != '/' {
		return place{}
	}
	return w.holes[0].join(string(w.b[1:]))
}

// slice keeps the holes in a part of w.
func (w word) slice(from, to int) word {
	before := bytes.Count(w.b[:from], []byte{0})
	inside := bytes.Count(w.b[from:to], []byte{0})
	return word{text: w.text.slice(from, to), quoted: w.quoted, holes: w.holes[before : before+inside]}
}

// installable reads w as `flake#output`, for a command that runs in cwd.
func (w word) installable(kind Kind, cwd place) (Ref, bool) {
	hash := bytes.IndexByte(w.b, '#')
	if hash < 0 {
		return Ref{}, false
	}
	ref := Ref{Kind: kind}
	flake := w.slice(0, hash)
	if rest, ok := bytes.CutPrefix(flake.b, []byte("path:")); ok {
		ref.Exact = true
		flake = flake.slice(len(flake.b)-len(rest), len(flake.b))
	} else if rest, ok := bytes.CutPrefix(flake.b, []byte("git+file:")); ok {
		rest = bytes.TrimPrefix(rest, []byte("//"))
		flake = flake.slice(len(flake.b)-len(rest), len(flake.b))
	}
	if i := bytes.IndexByte(flake.b, '?'); i >= 0 {
		if bytes.Contains(flake.b[i:], []byte("dir=")) || bytes.Contains(flake.b[i:], []byte{0}) ||
			bytes.Contains(flake.b[i:], []byte("rev=")) || bytes.Contains(flake.b[i:], []byte("ref=")) {
			return Ref{}, false // another flake, or an older state of this one
		}
		flake = flake.slice(0, i)
	}
	switch s := string(flake.b); {
	case s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "\x00"):
	default:
		return Ref{}, false // from the registry, or an address
	}
	at := flake.path(cwd)
	if !at.ok {
		return Ref{}, false
	}
	ref.Dir, ref.Sure = at.dir, at.sure
	ref.fragment(w.slice(hash+1, len(w.b)))
	return ref, len(ref.Names) > 0
}

// fragment reads the names after the `#`.
func (r *Ref) fragment(w word) {
	if i := bytes.IndexByte(w.b, '^'); i >= 0 {
		w = w.slice(0, i)
	}
	if bytes.IndexByte(w.b, '%') >= 0 {
		return
	}
	add := func(name string, start, end int) {
		r.Names = append(r.Names, name)
		r.Ranges = append(r.Ranges, Span{w.pos(start), w.pos(end-1) + 1})
	}
	if r.Kind == NixOS || r.Kind == Darwin || r.Kind == Home {
		// These commands put quotes around the whole name.
		if name := strings.Trim(string(w.b), `"`); name != "" && !strings.ContainsFunc(name, func(c rune) bool { return !inName(c) && c != '.' && c != '@' }) {
			add(name, 0, len(w.b))
		}
		return
	}
	i := 0
	if len(w.b) > 0 && w.b[0] == '.' {
		r.Absolute, i = true, 1
	}
	for i < len(w.b) {
		start, name := i, ""
		if w.b[i] == '"' {
			end := bytes.IndexByte(w.b[i+1:], '"')
			if end <= 0 {
				break
			}
			name, i = string(w.b[i+1:i+1+end]), i+end+2
			if strings.ContainsAny(name, "\x00$\\") {
				break
			}
		} else {
			for i < len(w.b) && inName(rune(w.b[i])) {
				i++
			}
			name = string(w.b[start:i])
			if name == "" && w.b[i] == 0 && len(r.Names) == 1 && outputs.PerSystem(r.Names[0]) {
				name, i = AnySystem, i+1
			}
		}
		if name == "" || i < len(w.b) && w.b[i] != '.' {
			break
		}
		add(name, start, i)
		i++
	}
	if n := len(r.Names); n > 0 && r.Names[n-1] == AnySystem {
		r.Names, r.Ranges = r.Names[:n-1], r.Ranges[:n-1]
	}
}

func inName(c rune) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.ContainsRune("_-'+", c) && c != 0
}
