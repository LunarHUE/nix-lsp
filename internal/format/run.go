// Package format runs the Nix formatter the user has installed and turns its
// output into small edits. It never runs a program from the opened folder.
package format

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// defaults are the formatters to look for, best first. Each formats its input
// when it gets no arguments.
var defaults = []string{"nixfmt", "alejandra", "nixpkgs-fmt"}

// ErrNone is returned by Find when nothing is set and nothing is installed.
var ErrNone = errors.New("No Nix formatter found. Install nixfmt, alejandra or nixpkgs-fmt, or set nixls.formatter")

// timeout is a variable for the tests.
var timeout = 10 * time.Second

// Find returns the formatter to run, with its arguments. setting is the program
// the user chose, with its arguments, or empty. path is the PATH to search, and
// roots are the opened folders.
func Find(setting []string, path string, roots []string) ([]string, error) {
	if len(setting) == 0 {
		for _, name := range defaults {
			if found, _ := search(name, path, roots); found != "" {
				return []string{found}, nil
			}
		}
		return nil, ErrNone
	}
	name := setting[0]
	var found string
	var refused bool
	switch {
	case filepath.IsAbs(name):
		if refused = fromRoots(name, roots); !refused && isProgram(name) {
			found = name
		}
	case filepath.Base(name) != name:
		return nil, fmt.Errorf("nixls.formatter: '%s' must be a name or an absolute path", name)
	default:
		found, refused = search(name, path, roots)
	}
	switch {
	case found != "":
		return append([]string{found}, setting[1:]...), nil
	case refused:
		return nil, fmt.Errorf("nixls.formatter: '%s' is inside the opened folder, so nixls does not run it", name)
	}
	return nil, fmt.Errorf("nixls.formatter: '%s' was not found", name)
}

// Installed returns the program called name on path, or "" when there is none
// outside of roots.
func Installed(name, path string, roots []string) string {
	found, _ := search(name, path, roots)
	return found
}

// search finds name on path. refused reports whether a program was passed over
// because it comes from the opened folders.
func search(name, path string, roots []string) (found string, refused bool) {
	for _, dir := range filepath.SplitList(path) {
		// A relative entry depends on the folder the editor was started in.
		if !filepath.IsAbs(dir) {
			continue
		}
		program := filepath.Join(dir, name)
		if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
			program += ".exe"
		}
		if !isProgram(program) {
			continue
		}
		if !fromRoots(program, roots) {
			return program, refused
		}
		refused = true
	}
	return "", refused
}

func isProgram(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Ext(path), ".exe")
	}
	return info.Mode()&0o111 != 0
}

// fromRoots reports whether path, or a link it leads through, is inside one of
// roots. It compares the directories themselves, so another spelling of a root
// does not matter.
func fromRoots(path string, roots []string) bool {
	var infos []os.FileInfo
	for _, root := range roots {
		if info, err := os.Stat(root); err == nil {
			infos = append(infos, info)
		}
	}
	inside := func(path string) bool {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if info, err := os.Stat(dir); err == nil {
				for _, root := range infos {
					if os.SameFile(info, root) {
						return true
					}
				}
			}
			if dir == filepath.Dir(dir) {
				return false
			}
		}
	}
	for range 40 {
		if inside(path) {
			return true
		}
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return false // there is no such program
		}
		path = filepath.Join(dir, filepath.Base(path))
		if inside(path) {
			return true
		}
		target, err := os.Readlink(path)
		if err != nil {
			return false // the end of the links
		}
		if path = target; !filepath.IsAbs(target) {
			path = filepath.Join(dir, target)
		}
	}
	return true
}

// Run gives source to command and returns what it prints. An error is a message
// for the user, except when ctx ended.
func Run(ctx context.Context, command []string, source []byte) ([]byte, error) {
	name := filepath.Base(command[0])
	limited, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(limited, command[0], command[1:]...)
	// Some formatters read settings from the working directory.
	cmd.Dir = "/"
	// A child that keeps the output open must not outlast the timeout.
	cmd.WaitDelay = time.Second
	stdout := &output{limit: 1<<20 + 8*len(source), full: cancel}
	stderr := &output{limit: 1 << 16}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(source), stdout, stderr
	err := cmd.Run()
	formatted := stdout.text.Bytes()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case stdout.over:
		return nil, fmt.Errorf("%s printed far more than the file holds", name)
	case limited.Err() != nil:
		return nil, fmt.Errorf("%s took longer than %v", name, timeout)
	case err != nil:
		reason := summary(stderr.text.String())
		if reason == "" {
			reason = err.Error()
		}
		return nil, fmt.Errorf("%s failed: %s", name, reason)
	case len(formatted) == 0 && len(bytes.TrimSpace(source)) > 0:
		return nil, fmt.Errorf("%s printed nothing", name)
	case !utf8.Valid(formatted):
		return nil, fmt.Errorf("%s printed something that is not UTF-8 text", name)
	}
	return formatted, nil
}

// output keeps up to limit bytes and drops the rest. full, if set, is called
// when there are more.
//
// The buffer is not embedded, because its ReadFrom would go around the limit.
type output struct {
	text  bytes.Buffer
	limit int
	over  bool
	full  func()
}

func (o *output) Write(p []byte) (int, error) {
	if room := o.limit - o.text.Len(); len(p) > room {
		o.over = true
		o.text.Write(p[:room])
		if o.full != nil {
			o.full()
		}
		return len(p), nil
	}
	return o.text.Write(p)
}

var (
	colors  = regexp.MustCompile("\x1b\\[[0-9;]*m")
	excerpt = regexp.MustCompile(`^\s*\d*\s*\|`)
)

// summary makes one short line of what a formatter wrote to stderr. It leaves out
// warnings and the excerpt of the source.
func summary(text string) string {
	var words []string
	for line := range strings.Lines(colors.ReplaceAllString(text, "")) {
		if !excerpt.MatchString(line) && !strings.HasPrefix(strings.ToLower(line), "warning") {
			words = append(words, strings.Fields(line)...)
		}
	}
	short := []rune(strings.Join(words, " "))
	if len(short) > 200 {
		return string(short[:200]) + "..."
	}
	return string(short)
}
