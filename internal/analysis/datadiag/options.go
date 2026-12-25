package datadiag

import (
	_ "embed"
	"slices"
	"strings"
	"sync"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// firstSegmentSkip is the set of leading attrpath segments a module binding uses
// for module machinery rather than option values. A path under any of these is
// never a candidate for the unknown-option check.
var firstSegmentSkip = map[string]bool{
	"options":         true,
	"imports":         true,
	"_module":         true,
	"disabledModules": true,
}

// minServiceName is the shortest name offered below `services` and `programs`,
// where third-party modules add names of their own and short names are close to
// each other by chance, as tincr and tinc are.
const minServiceName = 5

//go:embed options.txt
var otherOptionsList string

// otherOptions holds option paths the option data cannot speak for; options.txt
// says which.
var otherOptions = sync.OnceValue(func() map[string]bool {
	paths := map[string]bool{}
	for line := range strings.Lines(otherOptionsList) {
		if !strings.HasPrefix(line, "#") {
			paths[strings.TrimSpace(line)] = true
		}
	}
	return paths
})

// OptionDiagnostics reports misspelled segments of module option paths. It runs
// only for a file that passes the module gate, and flags a name when all of these
// hold: it is no child of a known option group, it is one typing mistake away from
// a child, nothing says the name is real (options.txt, or an option declared in the
// same file), and the file makes sense with the correction. The option data has no
// renamed, hidden or third-party options, so an unknown name alone means nothing.
// A nil tree or index yields none.
func OptionDiagnostics(tree *syntax.Tree, index *options.Index) []Diagnostic {
	if tree == nil || index == nil {
		return nil
	}
	root, ok := index.Root()
	if !ok {
		return nil
	}
	bindings, gated := gatherModuleBindings(tree, index)
	if !gated {
		return nil
	}

	var findings []diag.Finding
	var declared map[string]bool
	judged := map[string][]string{} // corrections by misspelled path
	for _, b := range bindings {
		group, at, names := misspelling(root, b.segs)
		if len(names) == 0 {
			continue
		}
		path := strings.Join(b.segs[:at+1], ".")
		if declared == nil {
			declared = declaredOptions(tree)
		}
		if otherOptions()[path] || declared[path] {
			continue
		}
		fixes, ok := judged[path]
		if !ok {
			fixes = slices.DeleteFunc(names, func(name string) bool {
				return at == 1 && len(name) < minServiceName && (b.segs[0] == "services" || b.segs[0] == "programs") ||
					!explains(group, name, b.segs[:at+1], bindings)
			})
			fixes = fixes[:min(len(fixes), maxSuggestions)]
			judged[path] = fixes
		}
		if len(fixes) > 0 {
			findings = append(findings, diag.New(b.ranges[at], syntax.SeverityWarning, CodeUnknownOption,
				"unknown option: "+path+" (did you mean "+fixes[0]+"?)", quoteNames(fixes)...))
		}
	}
	return publish(tree, findings)
}

// explains reports whether every binding under the misspelled path makes sense
// once its last segment, a child of group, reads name. A path from a module this
// check knows nothing about rarely does.
func explains(group options.Cursor, name string, path []string, bindings []moduleBinding) bool {
	child, ok := group.Child(name)
	if !ok {
		return false
	}
	for _, b := range bindings {
		if len(b.segs) >= len(path) && slices.Equal(b.segs[:len(path)], path) && !fits(child, b.segs[len(path):], b.value) {
			return false
		}
	}
	return true
}

// fits reports whether value may be bound at segs below cur. A second misspelling
// further down still fits.
func fits(cur options.Cursor, segs []string, value syntax.Node) bool {
	for _, seg := range segs {
		if typ, ok := cur.Type(); ok {
			return options.ParseType(typ).Accepts(options.Literal{Kind: options.Attrs}) != options.Invalid
		}
		next, ok := cur.Wildcard()
		if !ok {
			next, ok = cur.Child(seg)
		}
		if !ok {
			return len(editdist.Nearest(seg, cur.ChildNames())) > 0
		}
		cur = next
	}
	if typ, ok := cur.Type(); ok {
		return options.ParseType(typ).Accepts(literal(value)) != options.Invalid
	}
	kind := literal(value).Kind
	return kind == 0 || kind == options.Attrs
}

// declaredOptions returns the paths the file declares under `options`, and the
// groups they are in.
func declaredOptions(tree *syntax.Tree) map[string]bool {
	declared := map[string]bool{}
	var walk func(node syntax.Node, prefix []string, depth int)
	walk = func(node syntax.Node, prefix []string, depth int) {
		if depth > maxUnwrap {
			return
		}
		node = syntax.Unwrap(node)
		if node.Kind() == "binary_expression" { // { a = ...; } // { b = ...; }
			walk(node.ChildByFieldName("left"), prefix, depth+1)
			walk(node.ChildByFieldName("right"), prefix, depth+1)
			return
		}
		for _, entry := range attrsetBindingSet(node).NamedChildren() {
			if entry.Kind() != "binding" {
				continue
			}
			segs, _, ok := attrpathSegments(entry.ChildByFieldName("attrpath"))
			if !ok || len(prefix) == 0 && segs[0] != "options" {
				continue
			}
			path := concatStrings(prefix, segs)
			for n := 2; n <= len(path); n++ {
				declared[strings.Join(path[1:n], ".")] = true
			}
			walk(entry.ChildByFieldName("expression"), path, depth+1)
		}
	}
	body, _ := moduleShape(tree)
	walk(body, nil, 0)
	return declared
}

// moduleBinding is one enumerated, normalized module option binding: the full
// composed attrpath segments (one leading `config` stripped, module-machinery
// namespaces excluded), the matching per-segment source ranges, and the bound
// value expression.
type moduleBinding struct {
	segs   []string
	ranges []syntax.Range
	value  syntax.Node
}

// gatherModuleBindings applies the module gate and, when it passes, returns every
// normalized option binding in the file. gated is false when the top level is not
// an attribute set, or the file is not a module (no `config` formal and fewer than
// two exact documented-option hits); a caller must emit nothing in that case. It
// is the shared front half of the option-name and option-type checks, so both see
// exactly the same files and the same paths.
func gatherModuleBindings(tree *syntax.Tree, index *options.Index) (bindings []moduleBinding, gated bool) {
	body, configModule := moduleShape(tree)
	if body.IsZero() {
		return nil, false
	}
	bindingSet := childBindingSet(body)
	if bindingSet.IsZero() {
		return nil, false
	}

	var candidates []candidate
	enumerate(bindingSet, nil, nil, 0, &candidates)

	// Normalize each candidate (strip one leading `config`, drop module-machinery
	// namespaces) and count how many resolve exactly to a documented option; that
	// count is the plain-attrset half of the module gate.
	exactHits := 0
	for _, cand := range candidates {
		segs, ranges := cand.segs, cand.ranges
		if len(segs) > 0 && segs[0] == "config" {
			segs, ranges = segs[1:], ranges[1:]
		}
		if len(segs) == 0 || firstSegmentSkip[segs[0]] {
			continue
		}
		bindings = append(bindings, moduleBinding{segs: segs, ranges: ranges, value: cand.value})
		// A single name such as env can be in any set.
		if _, ok := index.Type(segs); ok && len(segs) > 1 {
			exactHits++
		}
	}

	// Module gate: never flag an arbitrary data attrset. A `config`-formal function
	// is a module by shape; otherwise demand at least two exact documented-option
	// hits before trusting the file to be a module.
	if !configModule && exactHits < 2 {
		return nil, false
	}
	return bindings, true
}

// candidate is one enumerated binding attrpath: the full composed segments, their
// matching source ranges, and the bound value expression.
type candidate struct {
	segs   []string
	ranges []syntax.Range
	value  syntax.Node
}

// enumerate walks a binding_set, recording each binding's full attrpath (composed
// with prefix) and recursing into a nested attribute-set value with that path as
// the new prefix. It records a candidate for every binding (a group prefix like
// `[networking]` yields no diagnostic on its own, so this is harmless) and never
// descends into a let binding list, an inherit, or a dynamic path.
func enumerate(bindingSet syntax.Node, prefixSegs []string, prefixRanges []syntax.Range, depth int, out *[]candidate) {
	if depth > maxUnwrap || bindingSet.IsZero() {
		return
	}
	for _, entry := range bindingSet.NamedChildren() {
		// Only plain bindings carry an option path; inherit/inherit_from do not.
		if entry.Kind() != "binding" {
			continue
		}
		segs, ranges, ok := attrpathSegments(entry.ChildByFieldName("attrpath"))
		if !ok {
			// A dynamic (${...}) or otherwise non-static segment: bail this binding.
			continue
		}
		fullSegs := concatStrings(prefixSegs, segs)
		fullRanges := concatRanges(prefixRanges, ranges)
		value := entry.ChildByFieldName("expression")
		*out = append(*out, candidate{segs: fullSegs, ranges: fullRanges, value: value})

		if inner := attrsetBindingSet(value); !inner.IsZero() {
			enumerate(inner, fullSegs, fullRanges, depth+1, out)
		}
	}
}

// misspelling walks segs into the option trie and returns the group and position
// of the first segment that is one typing mistake away from a child, with the
// names it may stand for. It accepts anything below an option or in the place of a
// "<name>" wildcard. A first segment is never misspelled: one that names no
// top-level group belongs to some other kind of file.
func misspelling(root options.Cursor, segs []string) (group options.Cursor, at int, names []string) {
	cur := root
	for i, seg := range segs {
		if cur.HasDoc() {
			break
		}
		next, ok := cur.Wildcard()
		if !ok {
			next, ok = cur.Child(seg)
		}
		if !ok {
			if i > 0 {
				names = editdist.Nearest(seg, cur.ChildNames())
			}
			return cur, i, names
		}
		cur = next
	}
	return cur, 0, nil
}

// moduleShape looks through wrappers and function bodies to the attribute set the
// file defines, reporting whether a function whose formals include `config` was
// passed through (the strong module signal). A top level that is not ultimately an
// attribute set yields a zero node.
func moduleShape(tree *syntax.Tree) (body syntax.Node, configModule bool) {
	node := syntax.Unwrap(tree.Body())
	for node.Kind() == "function_expression" {
		configModule = configModule || functionHasConfigFormal(node)
		node = syntax.Unwrap(node.ChildByFieldName("body"))
	}
	switch node.Kind() {
	case "attrset_expression", "rec_attrset_expression":
		return node, configModule
	}
	return syntax.Node{}, configModule
}

// functionHasConfigFormal reports whether fn is a destructured function one of
// whose formals is named `config`, the parameter every NixOS module receives.
func functionHasConfigFormal(fn syntax.Node) bool {
	formals := fn.ChildByFieldName("formals")
	if formals.IsZero() {
		return false
	}
	for _, child := range formals.NamedChildren() {
		if child.Kind() != "formal" {
			continue
		}
		name := child.ChildByFieldName("name")
		if !name.IsZero() && name.Kind() == "identifier" && name.Text() == "config" {
			return true
		}
	}
	return false
}

// childBindingSet returns the binding_set child of an attribute-set node.
func childBindingSet(attrset syntax.Node) syntax.Node {
	for _, child := range attrset.NamedChildren() {
		if child.Kind() == "binding_set" {
			return child
		}
	}
	return syntax.Node{}
}

// attrpathSegments returns the static text and source range of each attrpath
// segment, or ok=false when the attrpath is empty or holds any dynamic segment.
func attrpathSegments(attrpath syntax.Node) ([]string, []syntax.Range, bool) {
	if attrpath.IsZero() {
		return nil, nil, false
	}
	children := attrpath.NamedChildren()
	if len(children) == 0 {
		return nil, nil, false
	}
	segs := make([]string, 0, len(children))
	ranges := make([]syntax.Range, 0, len(children))
	for _, child := range children {
		v, ok := segmentText(child)
		if !ok {
			return nil, nil, false
		}
		segs = append(segs, v)
		ranges = append(ranges, child.Range())
	}
	return segs, ranges, true
}

// concatStrings returns a fresh slice of a followed by b, never aliasing either.
func concatStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

// concatRanges returns a fresh slice of a followed by b, never aliasing either.
func concatRanges(a, b []syntax.Range) []syntax.Range {
	out := make([]syntax.Range, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

// quoteNames returns names as they have to be written in an attribute path.
func quoteNames(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = syntax.QuoteAttr(name)
	}
	return out
}
