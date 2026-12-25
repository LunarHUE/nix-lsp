package server

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/eval"
	"github.com/wesleybaldwin/nix-lsp/internal/nixcmd"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
	"github.com/wesleybaldwin/nix-lsp/internal/vfs"
)

// maxShownPlaces is how many definitions a hover lists.
const maxShownPlaces = 20

// evaluatedValue starts the part of a hover that has the value.
const evaluatedValue = "Value in "

// evalHover adds to text, the description of the option at path, its value and the
// places that set it. text is "" when no list has the option. The result is then
// only not "" when the evaluation knows the option.
func (h *Handler) evalHover(ctx context.Context, doc *document, path []string, text string) string {
	ev := h.evalNow()
	if ev == nil {
		if text != "" && h.evalHint() {
			text += "\n\n---\n*nixls can also show the value and every place that sets it. That runs the code of this flake, so it is off until you turn on `nixls.eval.enable`.*"
		}
		return text
	}
	ctx, cancel := context.WithTimeout(ctx, evalHoverWait)
	defer cancel()
	host, option, err := ev.option(ctx, path, doc.path)
	switch {
	case text != "" && ctx.Err() != nil && err != nil:
		return text + "\n\n---\n*Still evaluating the value.*"
	case err != nil && text != "" && host.Name != "":
		return text + "\n\n---\n*No value from " + codeSpan(host.Name) + ": " + plainLine(err.Error()) + "*"
	case err != nil || option == nil:
		return text
	}
	if text == "" {
		text = (&options.Doc{
			Type: option.Type, Description: option.Description, Default: option.Default, Declarations: option.Declarations,
		}).MarkdownFor(path)
	}
	return text + "\n\n---\n" + doc.snap.valueMarkdown(host, option, doc.path)
}

// option asks for one option and learns whether file is a home-manager module.
func (ev *evaluation) option(ctx context.Context, path []string, file string) (eval.Host, *eval.Option, error) {
	engine, host, err := ev.selection(ctx)
	if err != nil {
		return host, nil, err
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		resolved = file // not saved yet
	}
	option, err := engine.Option(ctx, host, path, resolved)
	if option != nil && option.Prefix > 0 {
		ev.mu.Lock()
		ev.homeFiles[file] = true
		ev.mu.Unlock()
	}
	return host, option, err
}

func (s *Snapshot) valueMarkdown(host eval.Host, option *eval.Option, file string) string {
	var b strings.Builder
	name := codeSpan(host.Name)
	switch {
	case option.ValueError != "":
		b.WriteString("The value in " + name + " does not evaluate: " + plainLine(option.ValueError))
	case option.Value != "":
		b.WriteString(evaluatedValue + name + ":\n" + fence("nix", option.Value))
	default:
		b.WriteString("It has no value in " + name + ".")
	}
	places := option.Definitions
	switch {
	case !option.Set && option.Value != "":
		b.WriteString("\n\nNothing sets it, so this is the default.")
	case len(places) == 1:
		b.WriteString("\n\nSet in ")
	case len(places) > 1:
		fmt.Fprintf(&b, "\n\nSet in %d places:\n", len(places))
	}
	for i, place := range places {
		if !option.Set {
			break
		}
		if i == maxShownPlaces {
			fmt.Fprintf(&b, "- and %d more\n", len(places)-i)
			break
		}
		line := s.placeMarkdown(place, option.Path)
		if place.Priority != 0 && place.Priority != 100 {
			line += " with " + codeSpan(eval.PriorityName(place.Priority))
		}
		if len(places) > 1 {
			line = "- " + line
			if place.Value != "" && place.Value != option.Value {
				line += ": " + codeSpan(shorten(place.Value, 80))
			}
			line += "\n"
		}
		b.WriteString(line)
	}
	if option.Set && option.Priority > 0 && option.Priority < 100 {
		b.WriteString("\n\nLower priorities may be set too. The module system does not keep those.")
	}
	if s.unsaved(file) {
		b.WriteString("\n\nThis is from the saved files. This one has changes that are not saved.")
	}
	return strings.TrimRight(b.String(), "\n")
}

// placeMarkdown links to the line that sets path.
func (s *Snapshot) placeMarkdown(place eval.Definition, path []string) string {
	file := s.spelled(place.File)
	uri, err := vfs.PathToURI(file)
	if place.File == "" || err != nil {
		return codeSpan(place.Name)
	}
	return fileLink(strings.TrimPrefix(place.Name, "./"), uri, s.placeRange(file, path).Start.Line)
}

// fileLink links to a line of the file at uri, which counts from 0.
func fileLink(name, uri string, line int) string {
	line++
	// A parenthesis would end the link, and a bracket its text.
	uri = strings.NewReplacer("(", "%28", ")", "%29").Replace(uri)
	name = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "`", "\\`", "*", `\*`, "_", `\_`, "<", `\<`, "\n", " ").Replace(name)
	return fmt.Sprintf("[%s:%d](%s#L%d)", name, line, uri, line)
}

// placeRange is where the file sets path, or its start.
func (s *Snapshot) placeRange(path string, option []string) syntax.Range {
	file := s.file(path)
	if file == nil {
		return syntax.Range{}
	}
	at, _ := eval.Locate(file.Content(), option)
	return at
}

// spelled returns a path from nix, which has no symlinks, as the client spells it.
func (s *Snapshot) spelled(path string) string {
	if s.Disk != nil {
		if rel, ok := s.Disk.Rel(path); ok {
			return filepath.Join(s.Disk.Root, filepath.FromSlash(rel))
		}
	}
	return path
}

func (s *Snapshot) unsaved(path string) bool {
	open := s.Open[path]
	if open == nil {
		return false
	}
	saved, err := vfs.ReadRegular(path)
	return err != nil || !bytes.Equal(saved, open.File.Content())
}

// evalDefinition finds every place that sets the option at pos.
func (h *Handler) evalDefinition(ctx context.Context, doc *document, pos syntax.Position) []Location {
	ev := h.evalNow()
	if ev == nil {
		return nil
	}
	file, err := doc.file.Scopes(ctx)
	if err != nil {
		return nil
	}
	path, _, ok := file.OptionPathAt(doc.tree, pos)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, evalDefinitionWait)
	defer cancel()
	_, option, err := ev.option(ctx, path, doc.path)
	if err != nil || option == nil || !option.Set {
		return nil
	}
	var places []Location
	for _, definition := range option.Definitions {
		file := doc.snap.spelled(definition.File)
		target, err := vfs.PathToURI(file)
		if definition.File == "" || err != nil {
			continue
		}
		place := Location{URI: target, Range: toProtocolRange(doc.snap.placeRange(file, option.Path))}
		if !slices.Contains(places, place) {
			places = append(places, place)
		}
	}
	return places
}

// evalHint reports whether to say that this feature exists. It does so once per
// workspace, and only where the feature would work.
func (h *Handler) evalHint() bool {
	s := &h.eval
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.available || s.closed || s.hinting {
		return false
	}
	workspace := h.keeper.State()
	if workspace == nil {
		return false
	}
	s.hinting = true
	if _, err := nixcmd.Find(); err != nil || !workspace.HasFlake {
		return false
	}
	memory := readEvalMemory(s.cache, workspace.Root)
	if memory.Hinted {
		return false
	}
	memory.Hinted = true
	memory.write(s.cache, workspace.Root)
	return true
}

// fence puts text in a code block that it cannot end.
func fence(lang, text string) string {
	marks := "```"
	for strings.Contains(text, marks) {
		marks += "`"
	}
	return marks + lang + "\n" + text + "\n" + marks
}

// codeSpan shows text as it is, on one line.
func codeSpan(text string) string {
	text = strings.ReplaceAll(oneLine(text), "`", "'")
	return "`" + cmp.Or(text, " ") + "`"
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// plainLine keeps text from nix from becoming markup.
func plainLine(text string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "<", `\<`, "[", `\[`, "`", "\\`").Replace(oneLine(text))
}

func shorten(text string, limit int) string {
	if runes := []rune(oneLine(text)); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return text
}
