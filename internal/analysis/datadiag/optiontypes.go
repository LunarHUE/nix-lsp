package datadiag

import (
	"slices"
	"strconv"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/diag"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/editdist"
	"github.com/wesleybaldwin/nix-lsp/internal/analysis/options"
	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// enumMessageLimit is the largest number of enum values named in full in a
// mismatch message; a longer list shows enumMessageHead values plus ", ...".
const (
	enumMessageLimit = 6
	enumMessageHead  = 5
)

// CodeOptionTypeMismatch marks a documented option whose bound value is a literal
// of a kind that cannot match the option's declared type.
const CodeOptionTypeMismatch = "option-type-mismatch"

// OptionTypeDiagnostics reports module option bindings whose value is a literal the
// option's documented type rejects (a string where a boolean is expected, a string
// that is no value of an enum, and so on). It runs behind the same module gate as
// OptionDiagnostics and judges literals only, so it never second-guesses a computed
// value. A type options.ParseType does not fully know accepts anything. A nil tree
// or index yields none.
func OptionTypeDiagnostics(tree *syntax.Tree, index *options.Index) []Diagnostic {
	if tree == nil || index == nil {
		return nil
	}
	bindings, gated := gatherModuleBindings(tree, index)
	if !gated {
		return nil
	}

	var findings []diag.Finding
	for _, b := range bindings {
		typ, ok := index.Type(b.segs)
		if !ok {
			continue
		}
		value, want := literal(b.value), options.ParseType(typ)
		if want.Accepts(value) != options.Invalid || !isNixOSOption(b.segs, bindings, index) {
			continue
		}
		expects, fixes := expectation(typ, want, value)
		findings = append(findings, diag.New(unwrapParensOnce(b.value).Range(), syntax.SeverityWarning,
			CodeOptionTypeMismatch, "type mismatch: "+strings.Join(b.segs, ".")+" "+expects, fixes...))
	}
	return publish(tree, findings)
}

// isNixOSOption reports whether the option at segs has the NixOS type here. Home
// Manager, nix-darwin and devenv have options of the same name with types of their
// own, so those need a sign that the file is for NixOS: an option in a place that
// only NixOS has, or its string stateVersion, which is a number in nix-darwin.
func isNixOSOption(segs []string, bindings []moduleBinding, index *options.Index) bool {
	shared := false
	for n := 2; n <= len(segs) && !shared; n++ {
		_, ok := index.Type(segs[:n])
		shared = ok && otherOptions()[strings.Join(segs[:n], ".")]
	}
	return !shared || showsNixOS(bindings, index)
}

// showsNixOS reports whether the file defines something that only NixOS has.
func showsNixOS(bindings []moduleBinding, index *options.Index) bool {
	return slices.ContainsFunc(bindings, func(b moduleBinding) bool {
		if strings.Join(b.segs, ".") == "system.stateVersion" {
			return literal(b.value).Kind == options.String
		}
		_, ok := index.Type(b.segs)
		return ok && len(b.segs) > 1 && !otherOptions()[b.segs[0]+"."+b.segs[1]]
	})
}

// expectation says what the type wants instead of value, with replacements for a
// string that is close to a legal one.
func expectation(typ string, want options.Type, value options.Literal) (string, []string) {
	kind, enum := want.Kind(), want.EnumValues()
	switch {
	case value.Kind == options.String && kind == options.String && len(enum) > 0:
		var fixes []string
		for _, v := range enum {
			if len(fixes) < maxSuggestions && editdist.Levenshtein(value.Text, v) <= maxDistance {
				fixes = append(fixes, syntax.QuoteString(v))
			}
		}
		return "expects " + describeEnum(enum) + "; got " + strconv.Quote(value.Text), fixes
	case value.Kind == options.String && kind == options.String:
		typ = strings.TrimPrefix(typ, "null or ")
		if pattern, ok := strings.CutPrefix(typ, "string matching the pattern "); ok {
			return "does not match the expected pattern " + pattern, nil
		}
		return "expects a " + typ, nil
	case kind != 0 && kind != value.Kind && len(enum) > 0:
		return "expects " + describeEnum(enum) + "; got " + kindWords[value.Kind], nil
	case kind != 0 && kind != value.Kind:
		return "expects " + kindWords[kind] + ", got " + kindWords[value.Kind], nil
	}
	got := kindWords[value.Kind]
	if value.Text != "" && !value.Opaque {
		got = value.Text
	}
	return "expects " + typ + "; got " + got, nil
}

var kindWords = map[options.Kind]string{
	options.Null: "null", options.Bool: "boolean", options.Int: "integer", options.Float: "float",
	options.String: "string", options.List: "list", options.Attrs: "attribute set",
}

// describeEnum renders the legal-value phrase of an enum mismatch message:
// `one of "a", "b", ...`. Up to enumMessageLimit values are named in full; a
// longer list is truncated to enumMessageHead values followed by ", ..." so a
// wide enum does not bloat the message.
func describeEnum(values []string) string {
	show := values
	truncated := false
	if len(values) > enumMessageLimit {
		show = values[:enumMessageHead]
		truncated = true
	}
	quoted := make([]string, 0, len(show))
	for _, v := range show {
		quoted = append(quoted, strconv.Quote(v))
	}
	out := "one of " + strings.Join(quoted, ", ")
	if truncated {
		out += ", ..."
	}
	return out
}

// literal reads a value that is written out in full. The zero Literal stands for
// anything computed: a reference, a call, a select, a `with` or a `let`.
func literal(node syntax.Node) options.Literal {
	node = unwrapParensOnce(node)
	switch node.Kind() {
	case "string_expression":
		var text strings.Builder
		for _, child := range node.NamedChildren() {
			if child.Kind() != "string_fragment" {
				return options.Literal{Kind: options.String, Opaque: true}
			}
			text.WriteString(child.Text())
		}
		return options.Literal{Kind: options.String, Text: text.String()}
	case "indented_string_expression":
		return options.Literal{Kind: options.String, Opaque: true}
	case "integer_expression":
		return options.Literal{Kind: options.Int, Text: node.Text()}
	case "float_expression":
		return options.Literal{Kind: options.Float, Text: node.Text()}
	case "unary_expression":
		if node.ChildByFieldName("operator").Text() == "-" {
			if n := literal(node.ChildByFieldName("argument")); n.Kind == options.Int || n.Kind == options.Float {
				n.Text = "-" + n.Text
				return n
			}
		}
	case "list_expression":
		return options.Literal{Kind: options.List}
	case "attrset_expression", "rec_attrset_expression":
		return options.Literal{Kind: options.Attrs}
	case "variable_expression":
		switch text := node.Text(); text {
		case "true", "false":
			return options.Literal{Kind: options.Bool, Text: text}
		case "null":
			return options.Literal{Kind: options.Null}
		}
	}
	return options.Literal{}
}

// unwrapParensOnce returns the inner expression of a single parenthesized
// expression, or node unchanged.
func unwrapParensOnce(node syntax.Node) syntax.Node {
	if node.Kind() == "parenthesized_expression" {
		if inner := node.ChildByFieldName("expression"); !inner.IsZero() {
			return inner
		}
	}
	return node
}
