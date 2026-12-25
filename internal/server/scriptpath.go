package server

import (
	"hash/maphash"
	"path/filepath"
	"slices"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/facts"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/ignore"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scriptpath"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// scriptpath.go says which package a command in a shell script is from, and warns about
// one that no listed package has.

// commandHover describes the command at pos.
func commandHover(doc *document, file *scopes.File, pos syntax.Position) *Hover {
	s, ok := scriptpath.At(doc.tree, file, pos)
	if !ok {
		return nil
	}
	verb := " is in "
	if s.First { // nothing else can have it
		verb = " is from "
	}
	text := codeSpan(s.Command) + verb + codeSpan(s.Package) + ", "
	if s.Added {
		text += "which NixOS adds to the `path` of every service"
	} else {
		text += "listed in " + codeSpan(s.Option) + " at " + fileLink(filepath.Base(doc.path), doc.uri, s.Listed.Start.Line)
	}
	return wrapValueHover(text, s.Range)
}

// missing are the commands of a file that no package gives.
type missing struct {
	found []syntax.Diagnostic
	// asks are the questions that the diagnostics depend on. Until the workspace has
	// answered one, found lacks what it is about.
	asks []string
}

func missingCommands(tree *syntax.Tree, file *scopes.File, path string, own *ownView, rules ignore.Rules) (m missing) {
	if tree.Root().HasError() {
		return m
	}
	for _, script := range scriptpath.Check(tree, file, path) {
		var found []syntax.Diagnostic
		for _, d := range diag.Publish(tree, func() *diag.Guards { return diag.GuardsOf(tree) }, script.Findings) {
			if !silencedAt(rules, d.Diagnostic, script.Lines) {
				found = append(found, d.Diagnostic)
			}
		}
		if len(found) == 0 {
			continue
		}
		m.asks = append(m.asks, string(script.Question))
		if own != nil {
			if unsure, answered := own.names[string(script.Question)]; answered && !unsure {
				m.found = append(m.found, found...)
			}
		}
	}
	return m
}

// silencedAt reports whether a comment for one of the lines silences d.
func silencedAt(rules ignore.Rules, d syntax.Diagnostic, lines []int) bool {
	return slices.ContainsFunc(lines, func(line int) bool {
		d.Range.Start.Line = line
		return rules.Silences(d)
	})
}

// pathAnswers keeps what each file of the workspace says to the questions of package
// scriptpath, so that a new question does not parse them all again.
type pathAnswers struct {
	mu     sync.Mutex
	byPath map[string]pathAnswer
}

type pathAnswer struct {
	hash    uint64
	answers *scriptpath.Answers
}

// answers returns the questions among names that the file at path answers with yes.
func (p *ownPass) answers(path string, file *facts.File, names map[string]bool) map[string]bool {
	found := map[string]bool{}
	var has *scriptpath.Answers
	for name := range names {
		q, ok := scriptpath.AsQuestion(name)
		if !ok {
			continue
		}
		if has == nil {
			if has = p.answersOf(path, file); has == nil {
				return found
			}
		}
		if has.Affects(q, path) {
			found[name] = true
		}
	}
	return found
}

// answersOf returns nil for a file that has nothing to say.
func (p *ownPass) answersOf(path string, file *facts.File) *scriptpath.Answers {
	content := file.Content()
	hash := maphash.Bytes(ownSeed, content)
	p.paths.mu.Lock()
	last, ok := p.paths.byPath[path]
	p.paths.mu.Unlock()
	if ok && last.hash == hash {
		return last.answers
	}
	var answers *scriptpath.Answers
	if scriptpath.MayAnswer(content) {
		answers = scriptpath.Unread
		if len(content) < largeFile {
			if tree, err := file.Tree(p.ctx); err == nil && !tree.Root().HasError() {
				if names, err := file.Scopes(p.ctx); err == nil {
					answers = scriptpath.AnswersOf(tree, names)
				}
			}
		}
		if p.ctx.Err() != nil {
			return answers
		}
	}
	p.paths.mu.Lock()
	defer p.paths.mu.Unlock()
	if p.paths.byPath == nil {
		p.paths.byPath = map[string]pathAnswer{}
	}
	p.paths.byPath[path] = pathAnswer{hash, answers}
	return answers
}
