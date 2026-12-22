package drvattrs

import (
	"bytes"
	"slices"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// slot.go finds where completion can add a name. The tokens before the cursor tell
// whether a name is expected there, because they do not change with the code after
// it. The tree is then judged with the half-typed name taken out.

// Slot is a place to complete a name. Its Path leads to the set the name goes in,
// or to a license attribute, whose names come from lib.licenses.
type Slot struct {
	Call
	// Prefix is the part of the name before the cursor.
	Prefix string
	// Replace covers the whole name, also the part after the cursor.
	Replace syntax.Range
	// License reports that the name is a value, one of lib.licenses.
	License bool
}

// word is the dotted name at the cursor.
type word struct {
	// chain is where the dotted name starts, and start and end enclose the last name
	// of it up to the cursor, both the same when there is none yet.
	chain, start, end int
	above             []string // the names before the last dot
	before, after     string   // the tokens on both sides
	// license and builder report that the tokens allow a cursor in the value of a
	// license, and in the arguments of a builder. Only then is it worth parsing.
	license, builder bool
}

// wordAt returns false inside a string or a comment.
func wordAt(src []byte, offset int) (word, bool) {
	tokens := slices.DeleteFunc(syntax.Lex(src), func(tok syntax.Token) bool {
		// A comment around the cursor stays, and is no name below.
		return tok.Kind == syntax.TokenComment && (offset <= tok.Start || offset > tok.End ||
			offset == tok.End && src[tok.Start] != '#')
	})
	text := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return string(src[tokens[i].Start:tokens[i].End])
	}
	next, _ := slices.BinarySearchFunc(tokens, offset, func(tok syntax.Token, offset int) int { return tok.Start - offset })
	last := next - 1 // the last token that starts before the cursor
	w := word{chain: offset, start: offset, end: offset, after: text(next)}
	if last < 0 {
		return w, false
	}
	switch tok := tokens[last]; {
	case tok.Kind == syntax.TokenIdent && offset <= tok.End:
		w.chain, w.start, w.end = tok.Start, tok.Start, tok.End
		last--
	case tok.Kind != syntax.TokenIdent && tok.Kind != syntax.TokenPunct:
		return w, false
	}
	for text(last) == "." && last > 0 && tokens[last-1].Kind == syntax.TokenIdent {
		w.above = append(w.above, text(last-1))
		w.chain = tokens[last-1].Start
		last -= 2
	}
	slices.Reverse(w.above)
	w.before = text(last)
	w.license = inLicense(src, tokens[:last+1])
	w.builder = slices.ContainsFunc(tokens, func(tok syntax.Token) bool {
		return tok.Kind == syntax.TokenIdent && namesBuilder(string(src[tok.Start:tok.End]))
	})
	return w, w.before != "."
}

func namesBuilder(name string) bool {
	return name == "overrideAttrs" || name == "overridePythonAttrs" || canonical(name) != ""
}

// inLicense reports whether the last '=' that is still open after tokens gives a
// license its value.
func inLicense(src []byte, tokens []syntax.Token) bool {
	depth := 0
	for _, tok := range slices.Backward(tokens) {
		switch string(src[tok.Start:tok.End]) {
		case "}", "]", ")", "in":
			depth++
		case "{", "${", "let":
			if depth == 0 {
				return false
			}
			depth--
		case "[", "(":
			depth = max(0, depth-1)
		case "=":
			if depth == 0 {
				return bytes.HasSuffix(bytes.TrimRight(src[:tok.Start], " \t\n\""), []byte("license"))
			}
		}
	}
	return false
}

// SlotAt returns where the name at pos goes, in code that may be half-typed.
func SlotAt(tree *syntax.Tree, file *scopes.File, pos syntax.Position) (Slot, bool) {
	src, offset := tree.Content(), tree.OffsetAt(pos)
	w, ok := wordAt(src, offset)
	if !ok {
		return Slot{}, false
	}
	call, ok := Call{}, false
	if w.license && w.before != "{" { // a ';' may end the head of a with
		call, ok = licenseSlot(tree, file, w)
	}
	license := ok
	if !ok && w.builder && (w.before == "{" || w.before == ";") {
		call, ok = nameSlot(tree, file, w)
	}
	return Slot{
		Call:    call,
		Prefix:  string(src[w.start:offset]),
		Replace: syntax.Range{Start: tree.PositionAt(w.start), End: tree.PositionAt(w.end)},
		License: license,
	}, ok
}

func nameSlot(tree *syntax.Tree, file *scopes.File, w word) (Call, bool) {
	src, start := tree.Content(), tree
	complete := w.after == "=" || w.after == "."
	if !complete && w.chain != w.end {
		// `meta.` before `src = 1;` reads as one path, without an error.
		if len(w.above) == 0 && !tree.Root().HasError() {
			return Call{}, false // some other name, such as a parameter
		}
		var err error
		if start, err = syntax.Parse(slices.Concat(src[:w.chain], src[w.end:])); err != nil {
			return Call{}, false
		}
	}
	except := ""
	if complete {
		except = string(src[w.start:w.end])
	}
	for candidate := range scopes.CompletionTrees(start, start.PositionAt(w.chain)) {
		set, ok := setAround(candidate, w.chain)
		if !ok {
			continue
		}
		in := file
		if candidate != tree {
			in = scopes.AnalyzeIn(file.Dialect, candidate)
		}
		if builder, root, path, ok := (finder{candidate, in}).call(set); ok {
			path = append(path, w.above...)
			if isLicense(path) {
				return Call{}, false // the names in lib.licenses are values, not attributes
			}
			return Call{Builder: builder, Path: path, Set: setNames(root, path, except)}, true
		}
	}
	return Call{}, false
}

// setAround returns the set that holds offset between its attributes.
func setAround(tree *syntax.Tree, offset int) (syntax.Node, bool) {
	n := descend(tree, func(child syntax.Node) bool {
		return child.StartByte() < offset && offset < child.EndByte()
	})
	for n.Kind() == "binding_set" || n.Kind() == "ERROR" {
		n = n.Parent()
	}
	return n, isSet(n)
}

// licenseSlot answers in the value of meta.license, after `licenses.` or under
// `with lib.licenses;`.
func licenseSlot(tree *syntax.Tree, file *scopes.File, w word) (Call, bool) {
	selected := len(w.above) > 0
	if selected && w.above[len(w.above)-1] != "licenses" {
		return Call{}, false
	}
	src := tree.Content()
	// A value in place of the name gives a whole binding, once with a ';' in case
	// that is not typed yet.
	for _, value := range []string{"null", "null;"} {
		candidate, err := syntax.Parse(slices.Concat(src[:w.chain], []byte(value), src[w.end:]))
		if err != nil {
			return Call{}, false
		}
		pos := candidate.PositionAt(w.chain)
		n := nodeAt(candidate, w.chain)
		if !selected && !underLicenses(n) {
			continue
		}
		call, ok := At(candidate, scopes.AnalyzeIn(file.Dialect, candidate), pos)
		if ok && !call.OnName && isLicense(call.Path) {
			call.Set = nil
			return call, true
		}
	}
	return Call{}, false
}

// underLicenses reports whether the nearest with around n, inside the same
// attribute, brings lib.licenses into scope.
func underLicenses(n syntax.Node) bool {
	for ; !n.IsZero() && n.Kind() != "binding"; n = n.Parent() {
		if n.Kind() == "with_expression" {
			return lastName(n.ChildByFieldName("environment")) == "licenses"
		}
	}
	return false
}
